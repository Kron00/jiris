// Package onvif finds cameras on the network and asks them for the addresses of their video.
package onvif

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	// ErrLogin says that the camera wants another name or password.
	ErrLogin = errors.New("the camera refuses the login")
	// ErrNone says that nobody speaks ONVIF there.
	ErrNone = errors.New("no ONVIF camera at this address")
)

// Found is a camera that answered.
type Found struct {
	Address  string `json:"address"`
	OnvifURL string `json:"onvif_url"`
	Maker    string `json:"maker"`
	Model    string `json:"model"`
}

const question = `<?xml version="1.0" encoding="UTF-8"?><e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope" xmlns:w="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery" xmlns:n="http://www.onvif.org/ver10/network/wsdl"><e:Header><w:MessageID>uuid:%s</w:MessageID><w:To>urn:schemas-xmlsoap-org:ws:2005:04:discovery</w:To><w:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe</w:Action></e:Header><e:Body><d:Probe><d:Types>n:NetworkVideoTransmitter</d:Types></d:Probe></e:Body></e:Envelope>`

// Discover asks all networks of this PC and waits for answers until ctx ends.
func Discover(ctx context.Context) ([]Found, error) {
	return discover(ctx, &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 3702})
}

func discover(ctx context.Context, to *net.UDPAddr) ([]Found, error) {
	var sources []*net.UDPAddr
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	for _, a := range addresses {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsLoopback() == to.IP.IsLoopback() {
			sources = append(sources, &net.UDPAddr{IP: n.IP})
		}
	}
	answers := make(chan []byte, 200)
	for _, source := range sources {
		conn, err := net.ListenUDP("udp4", source)
		if err != nil {
			continue
		}
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		defer stop()
		defer conn.Close()
		text := fmt.Appendf(nil, question, rand.Text())
		conn.WriteToUDP(text, to)
		time.AfterFunc(500*time.Millisecond, func() { conn.WriteToUDP(text, to) }) // UDP can get lost
		go func() {
			buffer := make([]byte, 64<<10)
			for {
				n, _, err := conn.ReadFromUDP(buffer)
				if err != nil {
					return
				}
				select {
				case answers <- bytes.Clone(buffer[:n]):
				default:
				}
			}
		}()
	}
	list, seen := []Found{}, map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return list, nil
		case text := <-answers:
			var a struct {
				Matches []struct {
					XAddrs string
					Scopes string
				} `xml:"Body>ProbeMatches>ProbeMatch"`
			}
			if xml.Unmarshal(text, &a) != nil {
				continue
			}
			for _, m := range a.Matches {
				for _, address := range strings.Fields(m.XAddrs) {
					u, err := url.Parse(address)
					if err != nil || u.Scheme != "http" && u.Scheme != "https" || net.ParseIP(u.Hostname()).To4() == nil || seen[u.Hostname()] {
						continue
					}
					seen[u.Hostname()] = true
					list = append(list, Found{Address: u.Hostname(), OnvifURL: address, Maker: scope(m.Scopes, "mfr/", "manufacturer/", "name/"), Model: scope(m.Scopes, "hardware/")})
				}
			}
		}
	}
}

// scope reads one of the descriptions, such as onvif://www.onvif.org/hardware/IPC-123.
func scope(all string, names ...string) string {
	for _, name := range names {
		for _, one := range strings.Fields(all) {
			if _, value, ok := strings.Cut(one, "onvif.org/"+name); ok {
				if text, err := url.PathUnescape(value); err == nil {
					return text
				}
			}
		}
	}
	return ""
}

// Stream is one video of a camera.
type Stream struct {
	URL           string
	Codec         string
	Width, Height int
	FPS           float64
}

// Camera is what a camera says about itself.
type Camera struct {
	URL, Maker, Model string
	Streams           []Stream
}

type client struct {
	http               *http.Client
	username, password string
	ahead              time.Duration // of the clock of the camera. A wrong clock makes a login fail
}

// Ask connects to a camera. address is a host, with or without a port, or an ONVIF URL.
func Ask(ctx context.Context, address, username, password string) (Camera, error) {
	c := &client{http: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, username: username, password: password}
	var tries []string
	switch _, _, err := net.SplitHostPort(address); {
	case strings.Contains(address, "://"):
		tries = []string{address}
	case err == nil:
		tries = []string{"http://" + address + "/onvif/device_service"}
	default:
		for _, port := range []string{"80", "8000", "8080", "2020", "8899"} {
			tries = append(tries, "http://"+net.JoinHostPort(address, port)+"/onvif/device_service")
		}
	}
	type clock struct {
		Date struct {
			Date struct{ Year, Month, Day int }
			Time struct{ Hour, Minute, Second int }
		} `xml:"Body>GetSystemDateAndTimeResponse>SystemDateAndTime>UTCDateTime"`
	}
	type reply struct {
		url string
		now clock
		err error
	}
	replies := make(chan reply, len(tries))
	for _, one := range tries {
		go func() {
			var now clock
			err := c.call(ctx, one, `<GetSystemDateAndTime xmlns="http://www.onvif.org/ver10/device/wsdl"/>`, false, &now)
			replies <- reply{one, now, err}
		}()
	}
	camera := Camera{}
	for range tries {
		r := <-replies
		if r.err != nil && !errors.Is(r.err, ErrLogin) {
			continue
		}
		camera.URL = r.url
		if d := r.now.Date.Date; d.Year > 2000 {
			t := r.now.Date.Time
			c.ahead = time.Until(time.Date(d.Year, time.Month(d.Month), d.Day, t.Hour, t.Minute, t.Second, 0, time.UTC))
		}
		break
	}
	if camera.URL == "" {
		return camera, ErrNone
	}
	var about struct {
		Maker string `xml:"Body>GetDeviceInformationResponse>Manufacturer"`
		Model string `xml:"Body>GetDeviceInformationResponse>Model"`
	}
	if err := c.call(ctx, camera.URL, `<GetDeviceInformation xmlns="http://www.onvif.org/ver10/device/wsdl"/>`, true, &about); err != nil {
		return camera, err
	}
	camera.Maker, camera.Model = about.Maker, about.Model
	var can struct {
		Media string `xml:"Body>GetCapabilitiesResponse>Capabilities>Media>XAddr"`
	}
	if err := c.call(ctx, camera.URL, `<GetCapabilities xmlns="http://www.onvif.org/ver10/device/wsdl"><Category>Media</Category></GetCapabilities>`, true, &can); err != nil {
		return camera, err
	}
	media, err := sameHost(can.Media, camera.URL)
	if err != nil {
		return camera, err
	}
	var profiles struct {
		List []struct {
			Token string `xml:"token,attr"`
			Video struct {
				Encoding   string
				Resolution struct{ Width, Height int }
				Rate       struct {
					Limit float64 `xml:"FrameRateLimit"`
				} `xml:"RateControl"`
			} `xml:"VideoEncoderConfiguration"`
		} `xml:"Body>GetProfilesResponse>Profiles"`
	}
	if err := c.call(ctx, media, `<GetProfiles xmlns="http://www.onvif.org/ver10/media/wsdl"/>`, true, &profiles); err != nil {
		return camera, err
	}
	for _, p := range profiles.List[:min(len(profiles.List), 8)] {
		var where struct {
			URI string `xml:"Body>GetStreamUriResponse>MediaUri>Uri"`
		}
		err := c.call(ctx, media, `<GetStreamUri xmlns="http://www.onvif.org/ver10/media/wsdl"><StreamSetup><Stream xmlns="http://www.onvif.org/ver10/schema">RTP-Unicast</Stream><Transport xmlns="http://www.onvif.org/ver10/schema"><Protocol>RTSP</Protocol></Transport></StreamSetup><ProfileToken>`+html.EscapeString(p.Token)+`</ProfileToken></GetStreamUri>`, true, &where)
		if err != nil {
			continue
		}
		address, err := sameHost(where.URI, camera.URL)
		if err != nil {
			continue
		}
		u, _ := url.Parse(address)
		u.User = nil // the login has its own fields
		camera.Streams = append(camera.Streams, Stream{URL: u.String(), Codec: strings.ToLower(strings.ReplaceAll(p.Video.Encoding, ".", "")),
			Width: p.Video.Resolution.Width, Height: p.Video.Resolution.Height, FPS: p.Video.Rate.Limit})
	}
	if len(camera.Streams) == 0 {
		return camera, errors.New("the camera names no video")
	}
	return camera, nil
}

// sameHost puts the host that worked into an address. Cameras behind a router, or with an old
// setting, name a host that nobody can reach. It also keeps the password from going to another host.
func sameHost(address, base string) (string, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return "", errors.New("the camera gives an address that is not valid")
	}
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	if u.Port() == "" {
		u.Host = b.Hostname()
		if strings.Contains(u.Host, ":") {
			u.Host = "[" + u.Host + "]"
		}
	} else {
		u.Host = net.JoinHostPort(b.Hostname(), u.Port())
	}
	return u.String(), nil
}

func (c *client) call(ctx context.Context, address, body string, login bool, into any) error {
	head := ""
	if login && c.username != "" {
		nonce := make([]byte, 16)
		rand.Read(nonce)
		at := time.Now().Add(c.ahead).UTC().Format("2006-01-02T15:04:05Z")
		sum := sha1.Sum([]byte(string(nonce) + at + c.password)) // the standard wants SHA-1
		head = `<s:Header><Security s:mustUnderstand="1" xmlns="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd"><UsernameToken><Username>` + html.EscapeString(c.username) +
			`</Username><Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">` + base64.StdEncoding.EncodeToString(sum[:]) +
			`</Password><Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">` + base64.StdEncoding.EncodeToString(nonce) +
			`</Nonce><Created xmlns="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">` + at + `</Created></UsernameToken></Security></s:Header>`
	}
	text := `<?xml version="1.0" encoding="UTF-8"?><s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope">` + head + `<s:Body>` + body + `</s:Body></s:Envelope>`
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(text))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/soap+xml; charset=utf-8")
	w, err := c.http.Do(r)
	if err != nil {
		return err
	}
	defer w.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(w.Body, 1<<20))
	if err != nil {
		return err
	}
	if w.StatusCode == http.StatusUnauthorized || bytes.Contains(answer, []byte("NotAuthorized")) || bytes.Contains(answer, []byte("FailedAuthentication")) {
		return ErrLogin
	}
	if w.StatusCode != http.StatusOK || !bytes.Contains(answer, []byte("Envelope")) {
		return fmt.Errorf("the camera answered %s", w.Status)
	}
	return xml.Unmarshal(answer, into)
}
