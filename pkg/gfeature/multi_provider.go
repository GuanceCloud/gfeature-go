package gfeature

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/multi"
)

// MultiProvider evaluates in priority order and records each tracking call once.
type MultiProvider struct {
	*multi.Provider
	children []*childBinding
	mu       sync.Mutex
	started  bool
	closed   bool
}

// Each composite listens on its own channel. The direct binding keeps Provider.EventChannel.
type childBinding struct {
	*Provider
	events chan openfeature.Event
	// A composite built around a live child can take it over after the old binding stops.
	canTakeOver bool
}

func (b *childBinding) EventChannel() <-chan openfeature.Event { return b.events }

// The composite owns child startup and shutdown. OpenFeature handles evaluation
// and events, with a single hook on the composite evaluation.
type multiChild struct {
	openfeature.FeatureProvider
	openfeature.EventHandler
}

func (multiChild) Hooks() []openfeature.Hook { return nil }

// NewMultiProvider creates a FirstSuccess provider. Put the primary first.
func NewMultiProvider(children ...*Provider) (*MultiProvider, error) {
	options := make([]multi.Option, 0, len(children))
	bindings := make(map[*Provider]*childBinding)
	var members []*childBinding
	var hooks []openfeature.Hook
	for i, child := range children {
		if child == nil {
			return nil, errors.New("nil GFeature child provider")
		}
		binding := bindings[child]
		if binding == nil {
			binding = &childBinding{Provider: child, events: make(chan openfeature.Event, cap(child.events)), canTakeOver: !child.isClosed()}
			bindings[child] = binding
			members = append(members, binding)
		}
		options = append(options, multi.WithProvider(fmt.Sprintf("gfeature-%d", i), multiChild{child, binding}))
		if len(hooks) == 0 {
			hooks = child.Hooks()
		}
	}
	options = append(options, multi.WithGlobalHooks(hooks...))
	root, err := multi.NewProvider(multi.StrategyFirstSuccess, options...)
	if err != nil {
		return nil, err
	}
	return &MultiProvider{Provider: root, children: members}, nil
}

func (p *MultiProvider) Init(evalCtx openfeature.EvaluationContext) error {
	return p.InitWithContext(context.Background(), evalCtx)
}

func (p *MultiProvider) InitWithContext(ctx context.Context, evalCtx openfeature.EvaluationContext) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Reserve the children before starting I/O so shutdown can cancel startup
	// without closing a child that another binding still uses.
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return providerInitClosedError()
	}
	for _, child := range p.children {
		child.retain(child)
	}
	p.mu.Unlock()
	// A failed health check must not cancel its siblings' initialization.
	errs := make([]error, len(p.children))
	var group sync.WaitGroup
	for i, child := range p.children {
		group.Go(func() {
			errs[i] = child.ensureInitialized(ctx, child)
		})
	}
	group.Wait()
	if !slices.Contains(errs, nil) {
		return errors.Join(errs...)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return providerInitClosedError()
	}
	if !p.started {
		if err := p.Provider.InitWithContext(ctx, evalCtx); err != nil {
			return err
		}
		p.started = true
	}
	return ctx.Err()
}

func (p *MultiProvider) Shutdown() {
	_ = p.ShutdownWithContext(context.Background())
}

func (p *MultiProvider) ShutdownWithContext(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	err := p.Provider.ShutdownWithContext(ctx)
	p.mu.Unlock()
	for _, child := range p.children {
		err = errors.Join(err, child.release(ctx, child))
	}
	return err
}

func (p *MultiProvider) Track(ctx context.Context, name string, evaluationContext openfeature.EvaluationContext, details openfeature.TrackingEventDetails) {
	var first *Provider
	for _, child := range p.children {
		if !child.readyForEvaluation() {
			continue
		}
		if first == nil {
			first = child.Provider
		}
		if child.config.TrackingHandler != nil {
			child.Track(ctx, name, evaluationContext, details)
			return
		}
	}
	if first != nil {
		first.Track(ctx, name, evaluationContext, details)
	}
}
