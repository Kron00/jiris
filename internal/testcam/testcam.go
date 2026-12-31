// Package testcam is a camera for tests: an RTSP server with a login. ffmpeg makes the picture.
package testcam

import (
	"errors"
	"net"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/pion/rtp"
)

const (
	Username = "tester"
	Password = "p@ss:w/rd" // with characters that break a careless address
)

// Camera is a running test camera.
type Camera struct {
	URL    string      // without the login
	Basic  atomic.Bool // it takes the password only in readable form, as very old cameras do
	Heard  atomic.Bool // somebody sent the password in readable form
	server *gortsplib.Server
	mutex  sync.Mutex
	stream *gortsplib.ServerStream
	ffmpeg *exec.Cmd
}

// Start runs a camera until the test ends. video is the ffmpeg encoder, such as libx264.
func Start(t testing.TB, video string, audio bool) *Camera {
	if audio {
		return StartWith(t, video, "aac", "testsrc2=size=640x360:rate=10")
	}
	return StartWith(t, video, "", "testsrc2=size=640x360:rate=10")
}

// StartWith also chooses the encoder of the sound ("" for none) and the picture, a source of ffmpeg's lavfi.
func StartWith(t testing.TB, video, audio, picture string) *Camera {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c, err := open(listener, video, audio, "-re", "-f", "lavfi", "-i", picture)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Stop)
	return c
}

// Open runs a camera at an address such as 127.0.0.1:5540. input is what ffmpeg shows, such as -i and a file.
func Open(address, video, audio string, input ...string) (*Camera, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	return open(listener, video, audio, input...)
}

func open(listener net.Listener, video, audio string, input ...string) (*Camera, error) {
	address := listener.Addr().String()
	c := &Camera{URL: "rtsp://" + address + "/live"}
	// Not a free port that is closed and opened again: another test can take it in between.
	c.server = &gortsplib.Server{Handler: c, RTSPAddress: address, Listen: func(string, string) (net.Listener, error) { return listener, nil }}
	if err := c.server.Start(); err != nil {
		return nil, err
	}
	args := append([]string{"-hide_banner", "-loglevel", "error"}, input...)
	if audio != "" {
		rate := "16000"
		if strings.HasPrefix(audio, "pcm_") { // G.711, as real cameras send it
			rate = "8000"
		}
		args = append(args, "-re", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate="+rate, "-map", "0:v", "-map", "1:a", "-c:a", audio)
	}
	args = append(args, "-c:v", video, "-preset", "ultrafast", "-g", "10", "-threads", "1", "-pix_fmt", "yuv420p")
	args = append(args, "-f", "rtsp", "-rtsp_transport", "tcp", "rtsp://"+address+"/publish")
	c.ffmpeg = exec.Command("ffmpeg", args...)
	if err := c.ffmpeg.Start(); err != nil {
		c.server.Close()
		return nil, err
	}
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		c.mutex.Lock()
		ready := c.stream != nil
		c.mutex.Unlock()
		if ready {
			return c, nil
		}
		if time.Now().After(deadline) {
			c.Stop()
			return nil, errors.New("the test camera did not start")
		}
	}
}

// Stop turns the camera off, as when somebody pulls its plug.
func (c *Camera) Stop() {
	if c.ffmpeg != nil {
		c.ffmpeg.Process.Kill()
		c.ffmpeg.Wait()
		c.ffmpeg = nil
		c.server.Close()
	}
}

func ok() *base.Response { return &base.Response{StatusCode: base.StatusOK} }

func (c *Camera) OnAnnounce(ctx *gortsplib.ServerHandlerOnAnnounceCtx) (*base.Response, error) {
	stream := &gortsplib.ServerStream{Server: c.server, Desc: ctx.Description}
	if err := stream.Initialize(); err != nil {
		return &base.Response{StatusCode: base.StatusInternalServerError}, err
	}
	c.mutex.Lock()
	c.stream = stream
	c.mutex.Unlock()
	return ok(), nil
}

func (c *Camera) OnRecord(ctx *gortsplib.ServerHandlerOnRecordCtx) (*base.Response, error) {
	ctx.Session.OnPacketRTPAny(func(m *description.Media, _ format.Format, pkt *rtp.Packet) {
		c.stream.WritePacketRTP(m, pkt)
	})
	return ok(), nil
}

func (c *Camera) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	if strings.HasPrefix(strings.Join(ctx.Request.Header["Authorization"], ""), "Basic ") {
		c.Heard.Store(true)
	}
	if c.Basic.Load() && !c.Heard.Load() {
		return &base.Response{StatusCode: base.StatusUnauthorized, Header: base.Header{"WWW-Authenticate": base.HeaderValue{`Basic realm="old"`}}}, nil, nil
	}
	if !ctx.Conn.VerifyCredentials(ctx.Request, Username, Password) {
		return &base.Response{StatusCode: base.StatusUnauthorized}, nil, liberrors.ErrServerAuth{}
	}
	return ok(), c.stream, nil
}

func (c *Camera) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	if ctx.Session.State() == gortsplib.ServerSessionStatePreRecord {
		return ok(), nil, nil
	}
	return ok(), c.stream, nil
}

func (c *Camera) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) { return ok(), nil }
