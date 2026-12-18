package transport

import (
	"context"
	"errors"
)

var errUnexpectedSelection = errors.New("no matching native upload selection")

type nativeSelection struct {
	id   string
	pick SourcePick
}

// OpenFileForUpload joins two replies to the same request. Only the discovery
// socket supplies a file. The renderer may acknowledge or cancel the gesture.
func (s *WSServer) OpenFileForUpload(ctx context.Context, window Conn) (SourcePick, error) {
	if window == nil || s.broker == nil {
		return SourcePick{}, ErrNoDialogHost
	}
	store := s.sources
	selection := &nativeSelection{}
	kind := hostKind(HostCapUpload)
	kind.window = window
	kind.BeforeDeliver = func(id string) {
		store.mu.Lock()
		defer store.mu.Unlock()
		selection.id = id
		store.picker = selection
	}
	var answer hostAnswerBody
	err := s.broker.Request(ctx, kind, hostRequestParams{Capability: HostCapUpload}, &answer)
	store.mu.Lock()
	store.picker = nil
	pick := selection.pick
	store.mu.Unlock()
	if err == nil && !answer.Cancelled && answer.Path == "" && pick.Ticket != "" {
		return pick, nil
	}
	store.forget([]SourcePick{pick})
	if err == nil && !answer.Cancelled {
		err = errUnexpectedSelection
	}
	return SourcePick{}, err
}

func (s *SourceTicketStore) selected(ctx context.Context, id, path string) error {
	s.mu.Lock()
	pending := s.picker
	if pending == nil || pending.id != id || id == "" {
		s.mu.Unlock()
		return errUnexpectedSelection
	}
	pending.id = "" // consume before opening a potentially slow filesystem
	s.mu.Unlock()

	pick, err := s.Mint(ctx, path)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.picker != pending {
		s.mu.Unlock()
		s.forget([]SourcePick{pick})
		return errUnexpectedSelection
	}
	pending.pick = pick
	s.mu.Unlock()
	return nil
}
