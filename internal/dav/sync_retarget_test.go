package dav

import (
	"context"
	"testing"
)

// noETagColl omits the ETag from PUT answers, which RFC 4791 §5.3.4 asks of a
// server that stores something other than the exact bytes it was sent. listing
// also hides it from PROPFIND and GET.
type noETagColl struct {
	*fakeColl
	listing bool
}

func (c *noETagColl) Put(ctx context.Context, item Item) (Item, error) {
	stored, err := c.fakeColl.Put(ctx, item)
	stored.ETag = ""
	return stored, err
}

func (c *noETagColl) List(ctx context.Context) ([]ItemMeta, error) {
	list, err := c.fakeColl.List(ctx)
	if c.listing {
		for i := range list {
			list[i].ETag = ""
		}
	}
	return list, err
}

func (c *noETagColl) Get(ctx context.Context, href string) (Item, error) {
	item, err := c.fakeColl.Get(ctx, href)
	if c.listing {
		item.ETag = ""
	}
	return item, err
}

// Without a usable ETag the two sides used to overwrite each other in turn on
// every run, forever.
func TestBidiSettlesWithUnreliableETags(t *testing.T) {
	ctx := context.Background()
	servers := map[string]func(*fakeColl) Collection{
		"no etag on put": func(f *fakeColl) Collection { return &noETagColl{fakeColl: f} },
		"no etag at all": func(f *fakeColl) Collection { return &noETagColl{fakeColl: f, listing: true} },
		"etags churn":    func(f *fakeColl) Collection { return &churnColl{fakeColl: f} },
	}
	for name, wrap := range servers {
		t.Run(name, func(t *testing.T) {
			aBase, bBase := newFake(), newFake()
			a, b := &recordColl{Collection: wrap(aBase)}, &recordColl{Collection: wrap(bBase)}
			aBase.set("/a1", "ea1", body("U1", 1, "v1"))
			st := NewState()
			if _, err := Sync(ctx, a, b, st, biOpts(NewestWins)); err != nil {
				t.Fatalf("initial sync: %v", err)
			}
			a.reset()
			b.reset()
			for run := 1; run <= 3; run++ {
				res, err := Sync(ctx, a, b, st, biOpts(NewestWins))
				if err != nil {
					t.Fatalf("run %d: %v", run, err)
				}
				if res != (Result{}) || a.puts+b.puts != 0 {
					t.Fatalf("run %d wrote: result=%+v putsA=%d putsB=%d", run, res, a.puts, b.puts)
				}
			}

			// Real edits and deletions still travel.
			bHref := st.Items["U1"].DstHref
			bBase.set(bHref, "eb2", body("U1", 2, "v2"))
			if res, err := Sync(ctx, a, b, st, biOpts(NewestWins)); err != nil || (res != Result{Updated: 1}) {
				t.Fatalf("edit run = %+v, %v, want {Updated:1}", res, err)
			}
			if got := string(aBase.items["/a1"].Data); got != body("U1", 2, "v2") {
				t.Errorf("A = %q, want the edit from B", got)
			}
			delete(bBase.items, bHref)
			if res, err := Sync(ctx, a, b, st, biOpts(NewestWins)); err != nil || (res != Result{Deleted: 1}) {
				t.Fatalf("delete run = %+v, %v, want {Deleted:1}", res, err)
			}
			if len(aBase.items) != 0 {
				t.Error("deletion did not reach A")
			}
		})
	}
}

// racingColl lets a user edit the item right after our PUT.
type racingColl struct {
	*fakeColl
	edit string
}

func (c *racingColl) Put(ctx context.Context, item Item) (Item, error) {
	stored, err := c.fakeColl.Put(ctx, item)
	if c.edit != "" {
		c.set(stored.Href, "user-edit", c.edit)
		c.edit = ""
	}
	return stored, err
}

// An edit landing between the write and the read-back must not be mistaken for
// our own copy, or it would never reach the other side.
func TestBidiKeepsEditRacingTheReadBack(t *testing.T) {
	ctx := context.Background()
	a, b := newFake(), &racingColl{fakeColl: newFake(), edit: body("U1", 9, "user")}
	a.set("/a1", "ea1", body("U1", 1, "v1"))
	st := NewState()
	for i := 0; i < 2; i++ {
		if _, err := Sync(ctx, a, b, st, biOpts(NewestWins)); err != nil {
			t.Fatalf("sync %d: %v", i, err)
		}
	}
	if got := string(a.items["/a1"].Data); got != body("U1", 9, "user") {
		t.Errorf("A = %q, want the user's edit", got)
	}
}

// Turning a one-way job round starts with an empty state (the store clears it).
// The items already on the new destination must be found by UID, not duplicated.
func TestSyncOneWayTurnedRoundDoesNotDuplicate(t *testing.T) {
	ctx := context.Background()
	a, b := newFake(), newFake()
	a.set("/cal/original-name", "e1", "uid-A|v1")
	opts := Options{Direction: AToB, UID: uid}
	if _, err := Sync(ctx, a, b, NewState(), opts); err != nil {
		t.Fatalf("a-to-b: %v", err)
	}

	opts.Direction = BToA
	st := NewState()
	res, err := Sync(ctx, a, b, st, opts)
	if err != nil {
		t.Fatalf("b-to-a: %v", err)
	}
	if res != (Result{}) || len(a.items) != 1 {
		t.Fatalf("result = %+v with %d items on A, want nothing written and 1 item", res, len(a.items))
	}

	// The adopted copy is managed from now on.
	b.set(b.only(t).Href, "e2", "uid-A|v2")
	if res, err = Sync(ctx, a, b, st, opts); err != nil || (res != Result{Updated: 1}) {
		t.Fatalf("update = %+v, %v, want {Updated:1}", res, err)
	}
	if got := string(a.items["/cal/original-name"].Data); got != "uid-A|v2" {
		t.Errorf("A = %q, want v2 at the original href", got)
	}
}

// Same UID, different body on a first run: the source wins, in place.
func TestSyncOneWayAdoptsExistingCopyByUID(t *testing.T) {
	src, base := newFake(), newFake()
	dst := &recordColl{Collection: base}
	src.set("/a", "e1", "uid-A|source")
	base.set("/theirs", "t1", "uid-A|older copy")
	base.set("/foreign", "f1", "uid-F|not ours")

	res, err := Sync(context.Background(), src, dst, NewState(), Options{Direction: AToB, UID: uid})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if (res != Result{Updated: 1}) || len(base.items) != 2 || dst.deletes != 0 {
		t.Fatalf("result = %+v, %d items, %d deletes", res, len(base.items), dst.deletes)
	}
	if got := string(base.items["/theirs"].Data); got != "uid-A|source" {
		t.Errorf("copy = %q, want the source body", got)
	}
	if got := string(base.items["/foreign"].Data); got != "uid-F|not ours" {
		t.Errorf("foreign item changed: %q", got)
	}
}

// lateEditColl lets a user edit an item right after the run has listed it.
type lateEditColl struct {
	*fakeColl
	href, edit string
}

func (c *lateEditColl) List(ctx context.Context) ([]ItemMeta, error) {
	list, err := c.fakeColl.List(ctx)
	if c.edit != "" {
		c.set(c.href, "user-edit", c.edit)
		c.edit = ""
	}
	return list, err
}

// An edit made while a run is under way must neither be overwritten nor deleted.
func TestBidiDoesNotClobberAnEditMadeDuringTheRun(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(a *fakeColl)
	}{
		{"update", func(a *fakeColl) { a.set("/a1", "ea2", body("U1", 5, "fromA")) }},
		{"delete", func(a *fakeColl) { delete(a.items, "/a1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, base, st := synced(t)
			href := st.Items["U1"].DstHref
			b := &lateEditColl{fakeColl: base, href: href, edit: body("U1", 9, "user")}
			tc.change(a)

			if res, err := Sync(ctx, a, b, st, biOpts(NewestWins)); err != nil || res != (Result{}) {
				t.Fatalf("run during the edit = %+v, %v, want nothing written", res, err)
			}
			if got := string(b.items[href].Data); got != body("U1", 9, "user") {
				t.Fatalf("B = %q, the user's edit is lost", got)
			}
			if _, err := Sync(ctx, a, b, st, biOpts(NewestWins)); err != nil {
				t.Fatalf("next run: %v", err)
			}
			if got := string(a.only(t).Data); got != body("U1", 9, "user") {
				t.Errorf("A = %q, want the newer edit from B", got)
			}
		})
	}
}
