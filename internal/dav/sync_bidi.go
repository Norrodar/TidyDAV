package dav

import (
	"context"
	"errors"
	"fmt"
)

type hrefState struct {
	etag string
	hash string
	uid  string
}

type sideItem struct {
	href    string
	etag    string
	uid     string
	hash    string // body fingerprint, "" when none was recorded yet
	changed bool
	data    []byte // populated when fetched
}

// resolveSide lists a collection and resolves each item to a UID, fetching the
// body only for items that are new or whose ETag changed since the last sync. An
// ETag that moved while the body stayed the same is not a change: some servers
// omit the ETag when answering a PUT or reissue it later, and trusting it would
// send the item back and forth between the two sides on every run.
// New/changed items outside the date window are recorded in filtered (and left
// out of the result) so they are neither propagated nor deleted.
func resolveSide(ctx context.Context, coll Collection, list []ItemMeta, known map[string]hrefState, opts Options, filtered map[string]bool) (map[string]sideItem, error) {
	out := make(map[string]sideItem, len(list))
	for _, meta := range list {
		ks, isKnown := known[normHref(meta.Href)]
		if isKnown && meta.ETag != "" && ks.etag == meta.ETag {
			out[ks.uid] = sideItem{href: meta.Href, etag: meta.ETag, uid: ks.uid, hash: ks.hash}
			continue
		}
		item, err := coll.Get(ctx, meta.Href)
		if err != nil {
			return nil, fmt.Errorf("get %s: %w", meta.Href, err)
		}
		uid := opts.UID(item.Data)
		if uid == "" {
			uid = meta.Href
		}
		hash := bodyHash(item.Data)
		if isKnown && ks.uid == uid && ks.hash != "" && ks.hash == hash {
			out[uid] = sideItem{href: meta.Href, etag: meta.ETag, uid: uid, hash: hash, data: item.Data}
			continue
		}
		if !opts.inWindow(item.Data) {
			filtered[uid] = true
			continue
		}
		out[uid] = sideItem{href: meta.Href, etag: meta.ETag, uid: uid, hash: hash, changed: true, data: item.Data}
	}
	return out, nil
}

func dataOf(ctx context.Context, coll Collection, si sideItem) ([]byte, error) {
	if si.data != nil {
		return si.data, nil
	}
	item, err := coll.Get(ctx, si.href)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", si.href, err)
	}
	return item.Data, nil
}

// conditionally runs a write against the version of an item seen in this run's
// listing. A refusal is double-checked by reading the item: servers that reissue
// ETags refuse although nothing changed, and then the write is repeated without
// the condition. ErrPreconditionFailed is only returned for a real change.
func conditionally(ctx context.Context, coll Collection, seen sideItem, write func(etag string) error) error {
	err := write(seen.etag)
	if seen.etag == "" || !errors.Is(err, ErrPreconditionFailed) {
		return err
	}
	if seen.hash != "" {
		now, getErr := coll.Get(ctx, seen.href)
		if getErr != nil || bodyHash(now.Data) != seen.hash {
			return err
		}
	}
	return write("")
}

// copyItem copies si from one collection to another and returns the copy as the
// receiving server holds it. over is the item it replaces; for a new one only its
// href is set.
func copyItem(ctx context.Context, from, to Collection, si, over sideItem) (sideItem, error) {
	data, err := dataOf(ctx, from, si)
	if err != nil {
		return sideItem{}, err
	}
	var stored Item
	err = conditionally(ctx, to, over, func(etag string) error {
		var err error
		stored, err = to.Put(ctx, Item{Href: over.href, ETag: etag, Data: data})
		return err
	})
	if err != nil {
		return sideItem{}, fmt.Errorf("put %s: %w", over.href, err)
	}
	out := sideItem{href: stored.Href, etag: stored.ETag, uid: si.uid, hash: bodyHash(data)}
	if out.href == "" {
		out.href = over.href
	}
	// Learn the server's own rendering, as putMirror does. Here the other side's
	// edits count, though: if the ETag moved between our PUT and this read,
	// someone may have edited the item, so keep what we wrote as the baseline and
	// let the next run pick the edit up.
	if back, err := to.Get(ctx, out.href); err == nil && (out.etag == "" || back.ETag == "" || back.ETag == out.etag) {
		out.hash = bodyHash(back.Data)
		if back.ETag != "" {
			out.etag = back.ETag
		}
	}
	return out, nil
}

// pairState records both sides of an item as in sync.
func pairState(uid string, a, b sideItem) ItemState {
	return ItemState{
		UID:     uid,
		SrcHref: a.href, SrcETag: a.etag, SrcHash: a.hash,
		DstHref: b.href, DstETag: b.etag, DstHash: b.hash,
	}
}

// winnerIsA decides a both-changed conflict. SourceWins (and the newest-wins
// fallback when no Modified func is set) make A the winner.
func winnerIsA(ctx context.Context, a, b Collection, ai, bi sideItem, opts Options) (bool, error) {
	if opts.Conflict == SourceWins || opts.Modified == nil {
		return true, nil
	}
	aData, err := dataOf(ctx, a, ai)
	if err != nil {
		return false, err
	}
	bData, err := dataOf(ctx, b, bi)
	if err != nil {
		return false, err
	}
	return !opts.Modified(aData).Before(opts.Modified(bData)), nil // A wins on tie
}

// syncBidirectional reconciles both collections, propagating creates, updates and
// deletes in both directions. A change always beats a delete (no data loss); a
// both-changed conflict is resolved by opts.Conflict.
func syncBidirectional(ctx context.Context, a, b Collection, state *State, opts Options) (Result, error) {
	var res Result

	aKnown := make(map[string]hrefState)
	bKnown := make(map[string]hrefState)
	for _, st := range state.Items {
		if st.SrcHref != "" {
			aKnown[normHref(st.SrcHref)] = hrefState{etag: st.SrcETag, hash: st.SrcHash, uid: st.UID}
		}
		if st.DstHref != "" {
			bKnown[normHref(st.DstHref)] = hrefState{etag: st.DstETag, hash: st.DstHash, uid: st.UID}
		}
	}

	aList, err := a.List(ctx)
	if err != nil {
		return res, fmt.Errorf("list A: %w", err)
	}
	bList, err := b.List(ctx)
	if err != nil {
		return res, fmt.Errorf("list B: %w", err)
	}
	if err := guardVanished("A", len(aList), len(aKnown)); err != nil {
		return res, err
	}
	if err := guardVanished("B", len(bList), len(bKnown)); err != nil {
		return res, err
	}
	filtered := make(map[string]bool) // out-of-window UIDs: skipped, protected from deletion
	aSide, err := resolveSide(ctx, a, aList, aKnown, opts, filtered)
	if err != nil {
		return res, err
	}
	bSide, err := resolveSide(ctx, b, bList, bKnown, opts, filtered)
	if err != nil {
		return res, err
	}

	uids := make(map[string]struct{})
	for u := range aSide {
		uids[u] = struct{}{}
	}
	for u := range bSide {
		uids[u] = struct{}{}
	}
	for u := range state.Items {
		uids[u] = struct{}{}
	}

	for uid := range uids {
		if filtered[uid] {
			continue // outside the date window
		}
		ai, aOK := aSide[uid]
		bi, bOK := bSide[uid]
		st, stOK := state.Items[uid]

		switch {
		case aOK && bOK:
			switch {
			case !ai.changed && !bi.changed, ai.hash != "" && ai.hash == bi.hash:
				// In sync, or both sides already hold the same body: nothing to
				// write, only remember the current ETags.
				state.Items[uid] = pairState(uid, ai, bi)
			case ai.changed && !bi.changed:
				stored, err := copyItem(ctx, a, b, ai, bi)
				if errors.Is(err, ErrPreconditionFailed) {
					continue // edited just now: the next run sees both versions
				}
				if err != nil {
					return res, err
				}
				state.Items[uid] = pairState(uid, ai, stored)
				res.Updated++
			case bi.changed && !ai.changed:
				stored, err := copyItem(ctx, b, a, bi, ai)
				if errors.Is(err, ErrPreconditionFailed) {
					continue // edited just now: the next run sees both versions
				}
				if err != nil {
					return res, err
				}
				state.Items[uid] = pairState(uid, stored, bi)
				res.Updated++
			default:
				aWins, err := winnerIsA(ctx, a, b, ai, bi, opts)
				if err != nil {
					return res, err
				}
				if aWins {
					stored, err := copyItem(ctx, a, b, ai, bi)
					if errors.Is(err, ErrPreconditionFailed) {
						continue // edited just now: the next run sees both versions
					}
					if err != nil {
						return res, err
					}
					state.Items[uid] = pairState(uid, ai, stored)
				} else {
					stored, err := copyItem(ctx, b, a, bi, ai)
					if errors.Is(err, ErrPreconditionFailed) {
						continue // edited just now: the next run sees both versions
					}
					if err != nil {
						return res, err
					}
					state.Items[uid] = pairState(uid, stored, bi)
				}
				res.Updated++
			}

		case aOK && !bOK:
			if stOK && st.DstHref != "" && !ai.changed {
				err := conditionally(ctx, a, ai, func(etag string) error { return a.Delete(ctx, ai.href, etag) })
				if errors.Is(err, ErrPreconditionFailed) {
					continue // edited just now: the change beats the delete
				}
				if err != nil {
					return res, fmt.Errorf("delete A %s: %w", ai.href, err)
				}
				delete(state.Items, uid)
				res.Deleted++
			} else {
				stored, err := copyItem(ctx, a, b, ai, sideItem{href: destHref(uid, opts.suffix())})
				if err != nil {
					return res, err
				}
				state.Items[uid] = pairState(uid, ai, stored)
				res.Created++
			}

		case !aOK && bOK:
			if stOK && st.SrcHref != "" && !bi.changed {
				err := conditionally(ctx, b, bi, func(etag string) error { return b.Delete(ctx, bi.href, etag) })
				if errors.Is(err, ErrPreconditionFailed) {
					continue // edited just now: the change beats the delete
				}
				if err != nil {
					return res, fmt.Errorf("delete B %s: %w", bi.href, err)
				}
				delete(state.Items, uid)
				res.Deleted++
			} else {
				stored, err := copyItem(ctx, b, a, bi, sideItem{href: destHref(uid, opts.suffix())})
				if err != nil {
					return res, err
				}
				state.Items[uid] = pairState(uid, stored, bi)
				res.Created++
			}

		default:
			// gone from both sides since last sync
			delete(state.Items, uid)
		}
	}

	return res, nil
}
