package dav

import (
	"context"
	"fmt"
	"strings"
)

// Sync reconciles collections a and b according to opts, updating state in place.
func Sync(ctx context.Context, a, b Collection, state *State, opts Options) (Result, error) {
	if state.Items == nil {
		state.Items = map[string]ItemState{}
	}
	if opts.UID == nil {
		return Result{}, fmt.Errorf("dav: Options.UID is required")
	}

	switch opts.Direction {
	case AToB:
		return syncOneWay(ctx, a, b, state, opts)
	case BToA:
		return syncOneWay(ctx, b, a, state, opts)
	case Bidirectional:
		return syncBidirectional(ctx, a, b, state, opts)
	default:
		return Result{}, fmt.Errorf("dav: unknown direction %q", opts.Direction)
	}
}

// syncOneWay mirrors src onto dst: creates/updates changed items and deletes
// destination items whose source counterpart is gone. State.Items[*].Src* refer
// to src and Dst* to dst.
//
// It is a true mirror, not a change feed: the destination is listed and every
// known item is verified against it, so a copy deleted or edited on the
// destination is restored on the next run even though the source never changed.
// Verification compares body fingerprints rather than ETags, so a destination
// that reissues ETags on every listing does not trigger an endless rewrite.
// Destination items TidyDAV does not know about are left alone, unless they carry
// the UID of a source item: that is the same event or contact, so it is taken
// over instead of being created a second time.
func syncOneWay(ctx context.Context, src, dst Collection, state *State, opts Options) (Result, error) {
	var res Result
	uidFn := opts.UID

	stateBySrcHref := make(map[string]ItemState, len(state.Items))
	knownDst := 0
	for _, st := range state.Items {
		if st.SrcHref != "" {
			stateBySrcHref[st.SrcHref] = st
		}
		if st.DstHref != "" {
			knownDst++
		}
	}

	srcList, err := src.List(ctx)
	if err != nil {
		return res, fmt.Errorf("list source: %w", err)
	}
	if err := guardVanished("source", len(srcList), len(state.Items)); err != nil {
		return res, err
	}

	dstList, err := dst.List(ctx)
	if err != nil {
		return res, fmt.Errorf("list destination: %w", err)
	}
	// A destination that suddenly lists nothing is as suspicious as a source
	// that does: without this guard the mirror would happily re-upload the whole
	// collection into a wrong or broken endpoint.
	if err := guardVanished("destination", len(dstList), knownDst); err != nil {
		return res, err
	}
	dstIdx := indexByHref(dstList)

	seen := make(map[string]bool, len(srcList))
	filtered := make(map[string]bool) // out-of-window UIDs: skipped, protected from deletion

	// A destination object we cannot read is skipped, not fatal: aborting would
	// stop every later item and the deletion pass because of one broken resource
	// on the far side. The failures are reported once the run is through.
	var (
		unverified    int
		unverifiedErr error
	)
	noteUnverified := func(err error) {
		unverified++
		if unverifiedErr == nil {
			unverifiedErr = err
		}
	}

	// Built on first use: only an item without a recorded destination copy needs
	// it, and it costs one GET per destination object TidyDAV does not manage.
	var unmanaged map[string]dstCopy
	findUnmanaged := func(uid string) (dstCopy, bool) {
		if unmanaged == nil {
			unmanaged = indexUnmanaged(ctx, dst, dstList, state, uidFn, noteUnverified)
		}
		c, ok := unmanaged[uid]
		return c, ok
	}

	for _, meta := range srcList {
		var (
			checkedUID string // UID whose destination copy was already inspected
			status     dstStatus
			dstETag    string
			dstHash    string
			inspectErr error
		)

		// Source unchanged: still verify the destination copy. Skipping that
		// check is what used to make destination-side deletions and edits
		// permanent.
		if st, ok := stateBySrcHref[meta.Href]; ok && st.SrcETag == meta.ETag {
			cur, ok := state.Items[st.UID]
			if !ok {
				cur = st
			}
			status, dstETag, dstHash, inspectErr = inspectDst(ctx, dst, cur, dstIdx)
			if inspectErr != nil {
				noteUnverified(inspectErr)
				seen[st.UID] = true // never delete what could not be verified
				continue
			}
			checkedUID = st.UID
			if status == dstOK {
				seen[st.UID] = true
				cur.DstETag, cur.DstHash = dstETag, dstHash
				state.Items[st.UID] = cur
				continue // nothing to write
			}
			// Destination copy is missing or drifted: fall through, the repair
			// needs the source body.
		}

		item, err := src.Get(ctx, meta.Href)
		if err != nil {
			return res, fmt.Errorf("get %s: %w", meta.Href, err)
		}
		uid := uidFn(item.Data)
		if uid == "" {
			uid = meta.Href
		}
		if !opts.inWindow(item.Data) {
			filtered[uid] = true // outside the date window: don't sync, don't delete
			continue
		}
		seen[uid] = true

		cur := state.Items[uid]
		cur.UID = uid
		cur.SrcHref = meta.Href
		cur.SrcETag = meta.ETag
		srcHash := bodyHash(item.Data)
		// Compare bodies, not ETags: sources that reissue ETags without any
		// content change (a plain re-save on Nextcloud/SOGo) must not cause a
		// write. A changed body always changes the hash, so nothing is missed.
		//
		// No recorded fingerprint means no baseline (state from a release before
		// they existed): that is not evidence of a change. Treating it as one
		// would rewrite every item once after an upgrade whenever the source
		// hands out fresh ETags — the very mass re-upload the destination-side
		// adoption in inspectDst avoids. A genuinely new item reaches the
		// destination through dstMissing, not through this flag.
		srcChanged := cur.SrcHash != "" && cur.SrcHash != srcHash
		cur.SrcHash = srcHash

		if checkedUID != uid {
			status, dstETag, dstHash, inspectErr = inspectDst(ctx, dst, cur, dstIdx)
			if inspectErr != nil {
				noteUnverified(inspectErr)
				continue // seen above: protected from the deletion pass
			}
		}
		if status == dstMissing && cur.DstHref == "" {
			if found, ok := findUnmanaged(uid); ok {
				cur.DstHref, dstETag, dstHash = found.href, found.etag, found.hash
				status = dstDrifted // the source wins
				if found.hash == srcHash {
					status = dstOK
				}
			}
		}

		switch {
		case status == dstMissing:
			// Restore onto the remembered href when there is one: the worst case
			// of a href format mismatch is then a redundant overwrite, never a
			// duplicate.
			href := cur.DstHref
			if href == "" {
				href = destHref(uid, opts.suffix())
			}
			newHref, newETag, newHash, err := putMirror(ctx, dst, href, "", item.Data)
			if err != nil {
				return res, fmt.Errorf("create: %w", err)
			}
			cur.DstHref, cur.DstETag, cur.DstHash = newHref, newETag, newHash
			res.Created++
		case status == dstDrifted || srcChanged:
			newHref, newETag, newHash, err := putMirror(ctx, dst, cur.DstHref, cur.DstETag, item.Data)
			if err != nil {
				return res, fmt.Errorf("update %s: %w", cur.DstHref, err)
			}
			cur.DstHref, cur.DstETag, cur.DstHash = newHref, newETag, newHash
			res.Updated++
		default:
			// In sync on both sides; only refresh the recorded fingerprints.
			cur.DstETag, cur.DstHash = dstETag, dstHash
		}
		state.Items[uid] = cur
	}

	// Propagate deletions: state entries whose source item disappeared.
	for uid, st := range state.Items {
		if seen[uid] || filtered[uid] {
			continue
		}
		if st.DstHref != "" {
			// Skip the DELETE when the destination copy is already gone — and
			// do not count it either: the counter reports what this run removed
			// from the destination, not how many state entries it dropped.
			if _, ok := lookupMeta(dstIdx, st.DstHref); ok {
				if err := dst.Delete(ctx, st.DstHref); err != nil {
					return res, fmt.Errorf("delete %s: %w", st.DstHref, err)
				}
				res.Deleted++
			}
		}
		delete(state.Items, uid)
	}

	// Everything that could be done is done — including the deletions — before
	// the run reports the objects it could not read.
	if unverifiedErr != nil {
		return res, fmt.Errorf("%d destination item(s) could not be verified: %w", unverified, unverifiedErr)
	}
	return res, nil
}

// dstCopy is a destination object found by UID rather than through the state.
type dstCopy struct {
	href string
	etag string
	hash string
}

// indexUnmanaged reads every destination object the state does not reference and
// indexes it by UID. An object that cannot be read is reported and skipped, like
// everywhere else on the destination side.
func indexUnmanaged(ctx context.Context, dst Collection, list []ItemMeta, state *State, uidFn func([]byte) string, note func(error)) map[string]dstCopy {
	managed := make(map[string]bool, len(state.Items))
	for _, st := range state.Items {
		managed[normHref(st.DstHref)] = true
	}
	out := make(map[string]dstCopy)
	for _, meta := range list {
		if managed[normHref(meta.Href)] {
			continue
		}
		item, err := dst.Get(ctx, meta.Href)
		if err != nil {
			note(fmt.Errorf("inspect destination %s: %w", meta.Href, err))
			continue
		}
		uid := uidFn(item.Data)
		if uid == "" {
			continue
		}
		if _, dup := out[uid]; !dup {
			out[uid] = dstCopy{href: meta.Href, etag: meta.ETag, hash: bodyHash(item.Data)}
		}
	}
	return out
}

// destHref derives a safe destination href from a UID plus a suffix (e.g. .ics).
func destHref(uid, suffix string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		default:
			return '-'
		}
	}, uid)
	if safe == "" {
		safe = "item"
	}
	return safe + suffix
}
