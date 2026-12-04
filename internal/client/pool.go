package client

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xtaci/smux"
)

const (
	// spreadAt is how many streams every open tunnel carries before another
	// is opened, up to the configured number. On a lossy line a lost packet
	// holds up every stream of its tunnel until it is resent, so streams are
	// spread over a few tunnels rather than piled onto one.
	spreadAt = 2
	// spareIdle is how long an extra, empty tunnel is kept.
	spareIdle = 90 * time.Second
	// warmFor is how long the last tunnel stays open after the last stream.
	warmFor = 10 * time.Minute
	// coldAfter is the pause after which the next tunnel is preceded by the
	// drive page being opened again.
	coldAfter = 30 * time.Minute
)

var errUnavailable = errors.New("tunnel unavailable, retrying shortly")

// pool keeps a few tunnels open, spreads streams across them, and retires
// them: old ones drain and close, idle ones close, and the last one stays
// warm for a while so the next request does not wait for a handshake.
type pool struct {
	d   *dialer
	max int

	// brutal is the download rate in bytes/s asked of the server for each
	// tunnel (0: off), shared by all of them as one group.
	brutal uint64
	group  uint64
	said   atomic.Int32 // last Brutal answer logged: 0 none, 1 granted, 2 not

	mu        sync.Mutex
	tunnels   []*tunnel
	dialing   chan struct{} // closed when the dial in progress is done
	closed    bool
	failedAt  time.Time
	backoff   time.Duration
	lastEmpty time.Time // when the pool last had no tunnels
	warmed    bool      // prelude done for the current period of use
}

func newPool(d *dialer, max int) *pool {
	var g [8]byte
	_, _ = rand.Read(g[:])
	return &pool{d: d, max: max, group: binary.BigEndian.Uint64(g[:]), lastEmpty: time.Now()}
}

// open returns a new stream, dialing a tunnel if needed.
func (p *pool) open(ctx context.Context) (*smux.Stream, error) {
	for range 3 {
		t, err := p.pick(ctx)
		if err != nil {
			return nil, err
		}
		s, err := t.sess.OpenStream()
		p.mu.Lock()
		t.opening--
		p.mu.Unlock()
		if err == nil {
			return s, nil
		}
		p.drop(t)
	}
	return nil, errUnavailable
}

// pick returns the tunnel for a new stream, counted in its opening until
// the caller has opened the stream, so that a burst of requests sees the
// load it is about to add. When every tunnel is busy another is dialed in
// the background; only a request with no tunnel at all waits for one.
func (p *pool) pick(ctx context.Context) (*tunnel, error) {
	dialed := false
	for {
		p.mu.Lock()
		p.pruneLocked()
		var best *tunnel
		active := 0
		for _, t := range p.tunnels {
			if t.draining {
				continue
			}
			active++
			if best == nil || t.load() < best.load() {
				best = t
			}
		}
		if best != nil {
			if best.load() >= spreadAt && active < p.max && p.dialing == nil &&
				time.Since(p.failedAt) >= p.backoff {
				p.startDialLocked(ctx)
			}
			best.opening++
			p.mu.Unlock()
			return best, nil
		}
		if dialed {
			// The dial this request waited for failed.
			p.mu.Unlock()
			return nil, errUnavailable
		}
		wait := p.dialing
		if wait == nil {
			if d := p.backoff - time.Since(p.failedAt); d > 0 {
				p.mu.Unlock()
				// Hold the request until the next attempt rather than
				// failing it; applications see a slow connect instead of
				// an error.
				if d > 10*time.Second {
					return nil, errUnavailable
				}
				select {
				case <-time.After(d):
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			wait = p.startDialLocked(ctx)
			dialed = true
		}
		p.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// startDialLocked dials a tunnel in the background and returns p.dialing.
func (p *pool) startDialLocked(ctx context.Context) chan struct{} {
	done := make(chan struct{})
	p.dialing = done
	cold := !p.warmed
	go func() {
		t, err := p.dial(ctx, cold)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.dialing = nil
		defer close(done)
		if err != nil {
			p.failedAt = time.Now()
			p.backoff = min(max(2*p.backoff, time.Second), 30*time.Second)
			log.Printf("tunnel: %v", err)
			return
		}
		if p.closed {
			t.sess.Close()
			return
		}
		p.backoff = 0
		p.warmed = true
		p.tunnels = append(p.tunnels, t)
		log.Printf("tunnel up (%d open)", len(p.tunnels))
		if p.brutal > 0 {
			go p.askBrutal(t)
		}
	}()
	return done
}

func (p *pool) dial(ctx context.Context, cold bool) (*tunnel, error) {
	// A dial outlives the request that triggered it so that other waiting
	// requests can use the tunnel.
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if cold {
		p.d.prelude(dctx)
	}
	return p.d.tunnel(dctx)
}

func (p *pool) drop(t *tunnel) {
	p.mu.Lock()
	t.draining = true
	p.mu.Unlock()
	t.sess.Close()
}

// pruneLocked removes closed tunnels.
func (p *pool) pruneLocked() {
	had := len(p.tunnels) > 0
	kept := p.tunnels[:0]
	for _, t := range p.tunnels {
		if !t.sess.IsClosed() {
			kept = append(kept, t)
		}
	}
	clear(p.tunnels[len(kept):])
	p.tunnels = kept
	if had && len(kept) == 0 {
		p.lastEmpty = time.Now()
	}
}

// maintain runs until ctx ends, retiring tunnels and pinging the rest.
func (p *pool) maintain(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			p.mu.Lock()
			p.closed = true
			for _, t := range p.tunnels {
				t.sess.Close()
			}
			p.mu.Unlock()
			return
		case <-tick.C:
		}
		p.tick(time.Now())
	}
}

func (p *pool) tick(now time.Time) {
	var closing, pinging []*tunnel
	p.mu.Lock()
	p.pruneLocked()
	hadTunnels := len(p.tunnels) > 0
	busy := 0
	for _, t := range p.tunnels {
		if t.load() > 0 {
			busy++
			t.idleFrom = now
		}
	}
	kept := p.tunnels[:0]
	for _, t := range p.tunnels {
		n := t.load()
		idle := now.Sub(t.idleFrom)
		if now.Sub(t.born) > t.maxAge {
			t.draining = true // takes no new streams; closes once empty
		}
		spare := len(kept) > 0 || busy > 0
		retire := n == 0 && (t.draining || spare && idle > spareIdle || idle > warmFor)
		if retire {
			closing = append(closing, t)
			continue
		}
		kept = append(kept, t)
		if now.After(t.nextPing) {
			t.nextPing = now.Add(pingDelay())
			pinging = append(pinging, t)
		}
	}
	clear(p.tunnels[len(kept):])
	p.tunnels = kept
	if hadTunnels && len(p.tunnels) == 0 {
		p.lastEmpty = now
	}
	if len(p.tunnels) == 0 && now.Sub(p.lastEmpty) > coldAfter {
		p.warmed = false
	}
	p.mu.Unlock()

	for _, t := range closing {
		t.sess.Close()
	}
	for _, t := range pinging {
		if err := t.conn.Ping(); err != nil {
			t.sess.Close()
		}
	}
}
