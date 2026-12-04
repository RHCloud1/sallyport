package client

import (
	"encoding/binary"
	"io"
	"log"
	"time"

	"github.com/RHCloud1/sallyport/internal/proto"
)

// askBrutal asks the server to send on t at p.brutal bytes/s whatever the
// loss (TCP Brutal), all of this client's tunnels sharing that rate. A
// server without the kernel module says no and keeps its usual congestion
// control; an older server does not know the request and just closes it.
func (p *pool) askBrutal(t *tunnel) {
	s, err := t.sess.OpenStream()
	if err != nil {
		return
	}
	defer s.Close()
	_ = s.SetDeadline(time.Now().Add(20 * time.Second))
	req, _ := proto.AppendAddr(nil, proto.BrutalTarget)
	req = binary.BigEndian.AppendUint64(req, p.brutal)
	req = binary.BigEndian.AppendUint64(req, p.group)
	var answer [1]byte
	if _, err = s.Write(req); err == nil {
		_, err = io.ReadFull(s, answer[:])
	}
	if err != nil && t.sess.IsClosed() {
		return
	}
	said := int32(2)
	if err == nil && answer[0] == 1 {
		said = 1
	}
	if p.said.Swap(said) == said {
		return
	}
	if said == 1 {
		log.Printf("brutal: server sends at %d Mbps", p.brutal*8/1e6)
	} else {
		log.Print("brutal: not available on the server, it uses its own congestion control")
	}
}
