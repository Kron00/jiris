package detect

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func startFakeServer(t testing.TB, width, height int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "detect.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				fmt.Fprintf(c, `{"active":"cpu","model":"fake","width":%d,"height":%d,"labels":["person"],"detectors":[{"id":"cpu:0","kind":"cpu","name":"Fake","state":"ready","problem":null,"ms":1}]}`+"\n", width, height)
				r := bufio.NewReader(c)
				var buf []byte
				for {
					line, err := r.ReadBytes('\n')
					if err != nil {
						return
					}
					var in struct {
						ID            *uint64
						Width, Height int
					}
					if json.Unmarshal(line, &in) != nil || in.ID == nil {
						continue
					}
					need := in.Width * in.Height * 3
					if len(buf) < need {
						buf = make([]byte, need)
					}
					if _, err := io.ReadFull(r, buf[:need]); err != nil {
						return
					}
					fmt.Fprintf(c, `{"id":%d,"ms":1,"boxes":[{"label":"person","score":0.9,"box":[0.1,0.2,0.3,0.4]}]}`+"\n", *in.ID)
				}
			}(conn)
		}
	}()
	return path
}

func TestClientFind(t *testing.T) {
	path := startFakeServer(t, 320, 320)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Client{Path: path, Order: func() ([]string, string) { return []string{"cpu"}, "" }}
	go c.Run(ctx)
	for c.Status().Active == "" {
		time.Sleep(5 * time.Millisecond)
	}
	rgb := make([]byte, 320*320*3)
	boxes, err := c.Find(ctx, 320, 320, rgb)
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 1 || boxes[0].Label != "person" || boxes[0].Score != 0.9 {
		t.Fatalf("unexpected boxes: %+v", boxes)
	}
	// Wrong size returns ErrGone instead of corrupting the stream.
	if _, err := c.Find(ctx, 640, 640, rgb); err != ErrGone {
		t.Fatalf("expected ErrGone on wrong size, got %v", err)
	}
}

func BenchmarkClientFind320(b *testing.B) {
	path := startFakeServer(b, 320, 320)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Client{Path: path}
	go c.Run(ctx)
	for c.Status().Active == "" {
		time.Sleep(5 * time.Millisecond)
	}
	rgb := make([]byte, 320*320*3)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := c.Find(ctx, 320, 320, rgb); err != nil {
			b.Fatal(err)
		}
	}
}
