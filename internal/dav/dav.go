// Package dav synchronises CalDAV/CardDAV collections between two servers.
//
// The sync engine works against the Collection interface so it can be tested
// with an in-memory fake; real CalDAV/CardDAV clients implement the same
// interface. Items are matched across servers by their UID (extracted from the
// body), since hrefs and ETags are server-specific.
package dav

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ItemMeta is the cheap listing info for a DAV resource.
type ItemMeta struct {
	Href string
	ETag string
}

// Item is a DAV resource together with its body.
type Item struct {
	Href string
	ETag string
	Data []byte
}

// Collection is one side of a sync: a CalDAV calendar or CardDAV address book.
type Collection interface {
	List(ctx context.Context) ([]ItemMeta, error)
	Get(ctx context.Context, href string) (Item, error)
	// Put creates or replaces an item and returns the stored item (its
	// server-canonical Href and new ETag). With item.ETag set the write is
	// conditional: it fails with ErrPreconditionFailed when the server holds
	// another version by now.
	Put(ctx context.Context, item Item) (Item, error)
	// Delete removes an item, conditionally when etag is not empty (see Put).
	Delete(ctx context.Context, href, etag string) error
}

// ErrPreconditionFailed reports that an item changed on the server since its ETag
// was read, so a conditional write or delete was not carried out.
var ErrPreconditionFailed = errors.New("dav: item changed on the server in the meantime")

// Direction selects which way items flow.
type Direction string

const (
	AToB          Direction = "a-to-b"
	BToA          Direction = "b-to-a"
	Bidirectional Direction = "bidirectional"
)

// Conflict selects how a bidirectional conflict is resolved.
type Conflict string

const (
	NewestWins Conflict = "newest-wins"
	SourceWins Conflict = "source-wins"
)

// ItemState records, per UID, where an item lives and its last-seen ETags on
// each side, so changes and deletions can be detected between runs.
//
// The Hash fields are body fingerprints of each side: ETags alone
// cannot tell a real edit from a server that reissues ETags on every listing.
// They are optional and additive — states written before they existed simply
// carry empty values (see inspectDst and resolveSide).
type ItemState struct {
	UID     string `json:"uid"`
	SrcHref string `json:"srcHref"`
	SrcETag string `json:"srcETag"`
	// SrcHash fingerprints the source body as last read.
	SrcHash string `json:"srcHash,omitempty"`
	DstHref string `json:"dstHref"`
	DstETag string `json:"dstETag"`
	// DstHash fingerprints the destination body as the destination serves it.
	DstHash string `json:"dstHash,omitempty"`
}

// State is the persisted sync state for one job, keyed by UID.
type State struct {
	Items map[string]ItemState `json:"items"`
}

// NewState returns an empty state.
func NewState() *State { return &State{Items: map[string]ItemState{}} }

// Options configures a sync run.
type Options struct {
	Direction Direction
	Conflict  Conflict
	// UID extracts the stable cross-server identity from an item body.
	UID func([]byte) string
	// Modified extracts the last-modified time from an item body, used by the
	// newest-wins conflict policy. When nil, conflicts fall back to source-wins.
	Modified func([]byte) time.Time
	// HrefSuffix is appended to generated destination hrefs (".ics" for CalDAV,
	// ".vcf" for CardDAV). Defaults to ".ics".
	HrefSuffix string
	// WindowStart/WindowEnd optionally bound the sync to items whose start lies
	// within the range (CalDAV only). Zero bounds mean unbounded. Items outside
	// the window are neither propagated nor deleted.
	WindowStart time.Time
	WindowEnd   time.Time
}

func (o Options) suffix() string {
	if o.HrefSuffix == "" {
		return ".ics"
	}
	return o.HrefSuffix
}

// hasWindow reports whether a date window is configured.
func (o Options) hasWindow() bool {
	return !o.WindowStart.IsZero() || !o.WindowEnd.IsZero()
}

// inWindow reports whether an item body falls inside the configured window. With
// no window configured every item is in-window.
func (o Options) inWindow(data []byte) bool {
	if !o.hasWindow() {
		return true
	}
	return EventInWindow(data, o.WindowStart, o.WindowEnd)
}

// Result counts what a sync run changed on the destination side(s).
type Result struct {
	Created int
	Updated int
	Deleted int
}

// ErrCollectionVanished aborts a run in which one side suddenly lists nothing
// although the previous run recorded a whole collection there. That pattern
// almost always means a misconfigured or temporarily broken endpoint (a moved
// collection URL, a server answering PROPFIND with an empty result) rather than
// a genuine mass deletion — and propagating it would wipe the other side
// irreversibly.
//
// The block is deliberate and permanent until a human looks: the way out is to
// check the collection URLs and then reset the job's sync state, which makes
// TidyDAV accept what the two sides currently hold. For a one-way job that
// means the destination is filled from the source again.
var ErrCollectionVanished = errors.New(
	"dav: refusing to sync: one side is empty although the previous run saw a full collection there; " +
		"check the collection URLs, then reset the job's sync state to accept the current contents")

// vanishGuardThreshold is how many previously known items make a suddenly empty
// listing look like a broken endpoint rather than a user emptying a small
// calendar by hand. Below it, deletions propagate as usual.
const vanishGuardThreshold = 5

// guardVanished reports ErrCollectionVanished when a non-trivial collection
// listed nothing at all.
func guardVanished(side string, listed, known int) error {
	if listed == 0 && known >= vanishGuardThreshold {
		return fmt.Errorf("%w (side %s: 0 listed, %d known)", ErrCollectionVanished, side, known)
	}
	return nil
}
