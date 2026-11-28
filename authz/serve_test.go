package authz

import (
	"net"
	"testing"
	"time"
)

// A visitor that opens a connection and never finishes its request headers must be cut off,
// not hold the connection (and a goroutine) open for ever.
func TestPublicServerDropsAStalledRequest(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go Serve(ln, NewMux())
	t.Cleanup(func() { ln.Close() })

	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n")); err != nil { // headers never end
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(9 * time.Second))
	buf := make([]byte, 512)
	for {
		if _, err := c.Read(buf); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("the server still held a stalled request open after 9 s")
			}
			return // the server closed it
		}
	}
}
