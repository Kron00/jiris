package onvif

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fake is a camera whose clock is wrong and that names an address of the factory.
func fake(t *testing.T) *httptest.Server {
	late := -48 * time.Hour
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text, _ := io.ReadAll(r.Body)
		var in struct {
			Name     string `xml:"Header>Security>UsernameToken>Username"`
			Password string `xml:"Header>Security>UsernameToken>Password"`
			Nonce    string `xml:"Header>Security>UsernameToken>Nonce"`
			Created  string `xml:"Header>Security>UsernameToken>Created"`
			Body     struct {
				Inner string `xml:",innerxml"`
			}
		}
		if err := xml.Unmarshal(text, &in); err != nil {
			t.Error(err)
		}
		say := func(body string) {
			fmt.Fprintf(w, `<?xml version="1.0"?><SOAP:Envelope xmlns:SOAP="http://www.w3.org/2003/05/soap-envelope" xmlns:tds="a" xmlns:trt="b" xmlns:tt="c"><SOAP:Body>%s</SOAP:Body></SOAP:Envelope>`, body)
		}
		now := time.Now().Add(late).UTC()
		if strings.Contains(in.Body.Inner, "GetSystemDateAndTime") {
			say(fmt.Sprintf(`<tds:GetSystemDateAndTimeResponse><tds:SystemDateAndTime><tt:UTCDateTime><tt:Time><tt:Hour>%d</tt:Hour><tt:Minute>%d</tt:Minute><tt:Second>%d</tt:Second></tt:Time><tt:Date><tt:Year>%d</tt:Year><tt:Month>%d</tt:Month><tt:Day>%d</tt:Day></tt:Date></tt:UTCDateTime></tds:SystemDateAndTime></tds:GetSystemDateAndTimeResponse>`,
				now.Hour(), now.Minute(), now.Second(), now.Year(), now.Month(), now.Day()))
			return
		}
		nonce, _ := base64.StdEncoding.DecodeString(in.Nonce)
		sum := sha1.Sum([]byte(string(nonce) + in.Created + "p<w"))
		at, _ := time.Parse(time.RFC3339, in.Created)
		if in.Name != "a&b" || in.Password != base64.StdEncoding.EncodeToString(sum[:]) || at.Sub(now).Abs() > 5*time.Second {
			w.WriteHeader(400)
			say(`<SOAP:Fault><SOAP:Code><SOAP:Subcode><SOAP:Value>ter:NotAuthorized</SOAP:Value></SOAP:Subcode></SOAP:Code></SOAP:Fault>`)
			return
		}
		switch {
		case strings.Contains(in.Body.Inner, "GetDeviceInformation"):
			say(`<tds:GetDeviceInformationResponse><tds:Manufacturer>Example</tds:Manufacturer><tds:Model>Cam 1</tds:Model></tds:GetDeviceInformationResponse>`)
		case strings.Contains(in.Body.Inner, "GetCapabilities"):
			_, port, _ := net.SplitHostPort(r.Host)
			say(`<tds:GetCapabilitiesResponse><tds:Capabilities><tt:Media><tt:XAddr>http://192.0.2.88:` + port + `/onvif/media</tt:XAddr></tt:Media></tds:Capabilities></tds:GetCapabilitiesResponse>`)
		case strings.Contains(in.Body.Inner, "GetProfiles"):
			say(`<trt:GetProfilesResponse><trt:Profiles token="one"><tt:VideoEncoderConfiguration><tt:Encoding>H264</tt:Encoding><tt:Resolution><tt:Width>1920</tt:Width><tt:Height>1080</tt:Height></tt:Resolution><tt:RateControl><tt:FrameRateLimit>15</tt:FrameRateLimit></tt:RateControl></tt:VideoEncoderConfiguration></trt:Profiles><trt:Profiles token="two"/></trt:GetProfilesResponse>`)
		case strings.Contains(in.Body.Inner, ">one<"):
			say(`<trt:GetStreamUriResponse><trt:MediaUri><tt:Uri>rtsp://x:y@192.0.2.88:554/one?a=1&amp;b=2</tt:Uri></trt:MediaUri></trt:GetStreamUriResponse>`)
		default:
			w.WriteHeader(500)
		}
	}))
}

func TestAsk(t *testing.T) {
	server := fake(t)
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	c, err := Ask(t.Context(), host, "a&b", "p<w")
	if err != nil {
		t.Fatal(err)
	}
	want := Stream{URL: "rtsp://127.0.0.1:554/one?a=1&b=2", Codec: "h264", Width: 1920, Height: 1080, FPS: 15}
	if c.Maker != "Example" || c.Model != "Cam 1" || len(c.Streams) != 1 || c.Streams[0] != want {
		t.Fatalf("%+v", c)
	}
	if _, err := Ask(t.Context(), server.URL+"/onvif/device_service", "a&b", "wrong"); !errors.Is(err, ErrLogin) {
		t.Fatal(err)
	}
	if _, err := Ask(t.Context(), "127.0.0.1:1", "", ""); !errors.Is(err, ErrNone) {
		t.Fatal(err)
	}
}

func TestDiscover(t *testing.T) {
	camera, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer camera.Close()
	go func() {
		buffer := make([]byte, 10000)
		for {
			n, from, err := camera.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			if strings.Contains(string(buffer[:n]), "NetworkVideoTransmitter") {
				io.WriteString(udp{camera, from}, "nonsense")
				io.WriteString(udp{camera, from}, `<e:Envelope xmlns:e="a" xmlns:d="b"><e:Body><d:ProbeMatches><d:ProbeMatch><d:Scopes>onvif://www.onvif.org/name/Example onvif://www.onvif.org/hardware/IPC%201</d:Scopes><d:XAddrs>http://192.0.2.4/onvif/device_service http://[fe80::1]/onvif</d:XAddrs></d:ProbeMatch></d:ProbeMatches></e:Body></e:Envelope>`)
			}
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	list, err := discover(ctx, camera.LocalAddr().(*net.UDPAddr))
	if err != nil || len(list) != 1 || list[0] != (Found{"192.0.2.4", "http://192.0.2.4/onvif/device_service", "Example", "IPC 1"}) {
		t.Fatal(list, err)
	}
}

type udp struct {
	*net.UDPConn
	to *net.UDPAddr
}

func (u udp) Write(p []byte) (int, error) { return u.WriteToUDP(p, u.to) }
