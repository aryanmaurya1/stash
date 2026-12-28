package store

import "errors"

// ErrBurnInProgress means another request is already receiving a burn-after-read item.
var ErrBurnInProgress = errors.New("this burn-after-read item is already being opened")

// Burn is an exclusive claim on a burn-after-read item while it is being delivered.
// Exactly one of Commit or Abort takes effect; later calls do nothing.
type Burn struct {
	store *Store
	id    int64
	done  bool
}

// BeginBurn claims a burn-after-read item so only one reader can receive it, and returns the item as
// it stands under the claim. It fails with ErrBurnInProgress if another reader holds the claim, and
// with sql.ErrNoRows if the item is already gone.
func (s *Store) BeginBurn(id int64) (*Item, *Burn, error) {
	s.burnMu.Lock()
	if _, busy := s.burning[id]; busy {
		s.burnMu.Unlock()
		return nil, nil, ErrBurnInProgress
	}
	s.burning[id] = struct{}{}
	s.burnMu.Unlock()

	b := &Burn{store: s, id: id}
	// Load after claiming: a previous reader may have burned the item since the caller looked it up.
	it, err := s.Get(id)
	if err != nil {
		b.Abort()
		return nil, nil, err
	}
	return it, b, nil
}

// Commit permanently deletes the item, its blobs, and its share links, then releases the claim.
func (b *Burn) Commit() error {
	if b.done {
		return nil
	}
	defer b.Abort()
	return b.store.Delete(b.id)
}

// Abort releases the claim and leaves the item in place.
func (b *Burn) Abort() {
	if b.done {
		return
	}
	b.done = true
	b.store.burnMu.Lock()
	delete(b.store.burning, b.id)
	b.store.burnMu.Unlock()
}
