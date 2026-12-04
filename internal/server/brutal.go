package server

import (
	"encoding/binary"
	"hash/fnv"
	"io"
	"log"
	"sync"

	"github.com/xtaci/smux"
)

// brutalGain is the congestion window as a multiple of rate × RTT, in
// tenths; tcp-brutal suggests 1.5 to 2.
const brutalGain = 20

var brutalMissing sync.Once

// serveBrutal answers a client asking for TCP Brutal on its tunnel (see
// proto.BrutalTarget). Through a CDN the server's TCP connection ends at
// the CDN, so Brutal would not reach the lossy part and is refused.
func (s *Server) serveBrutal(stream *smux.Stream, t *tunnelInfo) {
	var req [16]byte
	if _, err := io.ReadFull(stream, req[:]); err != nil {
		return
	}
	rate := binary.BigEndian.Uint64(req[:8])
	if limit := s.state.Load().brutalMax; limit > 0 {
		rate = min(rate, limit)
	}
	// Group ids are per kernel user, which all tunnels share: mix in the
	// user name so one user cannot join another's group.
	h := fnv.New64a()
	h.Write([]byte(t.user))
	h.Write(req[8:])
	group := h.Sum64() | 1

	ok := false
	if rate > 0 && !t.viaCDN {
		if err := setBrutal(t.conn, rate, brutalGain, group); err != nil {
			brutalMissing.Do(func() { log.Printf("brutal unavailable: %v", err) })
		} else {
			ok = true
			if t.brutal.Swap(rate) != rate {
				log.Printf("brutal on: user=%s from=%s rate=%dMbps", t.user, t.from, rate*8/1e6)
			}
		}
	}
	answer := []byte{0}
	if ok {
		answer[0] = 1
	}
	_, _ = stream.Write(answer)
}
