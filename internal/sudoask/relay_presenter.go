package sudoask

import (
	"context"
	"sync"
	"time"
)

// RelayPresenter exchanges a host-side Broker prompt over the authenticated
// carrier. The supplied function only fetches an answer for this prompt.
type RelayPresenter struct {
	ctx     context.Context
	resolve func(Prompt, bool, []byte)
	ask     func(context.Context, Prompt) ([]byte, error)

	mu      sync.Mutex
	request string
	cancel  context.CancelFunc
}

func NewRelayPresenter(ctx context.Context, ask func(context.Context, Prompt) ([]byte, error), resolve func(Prompt, bool, []byte)) *RelayPresenter {
	return &RelayPresenter{ctx: ctx, resolve: resolve, ask: ask}
}

func (p *RelayPresenter) Present(prompt Prompt) error {
	ctx, cancel := context.WithTimeout(p.ctx, 2*time.Minute)
	p.mu.Lock()
	p.request, p.cancel = prompt.RequestID, cancel
	p.mu.Unlock()
	go func() {
		defer cancel()
		password, err := p.ask(ctx, prompt)
		defer clear(password)
		valid := err == nil && ctx.Err() == nil && ValidateSecret(password) == nil
		p.resolve(prompt, valid, password)
	}()
	return nil
}

func (p *RelayPresenter) Close(requestID, _ string, _ Reason) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if requestID == p.request {
		p.cancel()
		p.request, p.cancel = "", nil
	}
}
