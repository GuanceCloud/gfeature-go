package gfeature

import (
	"context"
	"time"
)

func (p *Provider) jitterDuration(base time.Duration) time.Duration {
	if base <= 0 || p.config.JitterRatio <= 0 {
		return base
	}
	p.randomMu.Lock()
	random := p.random.Float64()
	p.randomMu.Unlock()
	factor := 1 + ((random*2)-1)*p.config.JitterRatio
	return time.Duration(float64(base) * factor)
}

func nextBackoff(current, maximum time.Duration) time.Duration {
	if current <= 0 {
		return maximum
	}
	if current >= maximum || current > maximum/2 {
		return maximum
	}
	return current * 2
}

func waitFor(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
