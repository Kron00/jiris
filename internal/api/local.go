package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

// Certificate is for phones at home, which come without the tunnel. The box signs it itself. The
// app knows its fingerprint from a request through the tunnel or from an invitation.
func Certificate(ctx context.Context, s *store.Store) (tls.Certificate, string, error) {
	data, err := s.Keep(ctx, "certificate", func() ([]byte, error) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		number, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
		if err != nil {
			return nil, err
		}
		// The clock of a new PC can be wrong, and nobody checks these dates.
		form := &x509.Certificate{SerialNumber: number, Subject: pkix.Name{CommonName: "JIris"}, DNSNames: []string{"jiris.local"},
			NotBefore: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2060, 1, 1, 0, 0, 0, 0, time.UTC),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, form, form, &key.PublicKey, key)
		if err != nil {
			return nil, err
		}
		private, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, err
		}
		return append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})...), nil
	})
	if err != nil {
		return tls.Certificate{}, "", err
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return pair, "", err
	}
	sum := sha256.Sum256(pair.Certificate[0])
	return pair, hex.EncodeToString(sum[:]), nil
}

var tailnet = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// protected says if nobody can read this request on its way: HTTPS, the tunnel, Tailscale, or from
// this PC itself.
func protected(r *http.Request) bool {
	if r.TLS != nil || r.Context().Value(tunnelKey{}) != nil || r.Context().Value(localKey{}) != nil {
		return true
	}
	from, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := from.Addr().Unmap()
	return ip.IsLoopback() || tailnet[0].Contains(ip) || tailnet[1].Contains(ip)
}

// localInterface says if card is a real local network interface (not loopback, down, or virtual).
func localInterface(card net.Interface) bool {
	for _, start := range []string{"tailscale", "docker", "br-", "veth", "virbr"} {
		if strings.HasPrefix(card.Name, start) {
			return false
		}
	}
	return card.Flags&net.FlagUp != 0 && card.Flags&net.FlagLoopback == 0
}

// localAddresses are those that a phone in the same house can reach.
func (a *Server) localAddresses() []string {
	list := []string{}
	cards, _ := net.Interfaces()
	for _, card := range cards {
		if !localInterface(card) {
			continue
		}
		addresses, _ := card.Addrs()
		for _, address := range addresses {
			if n, ok := address.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
				list = append(list, net.JoinHostPort(n.IP.String(), a.LocalPort))
			}
		}
	}
	return list
}

// realLocalSubnets returns the subnets of real local network interfaces, excluding loopback,
// link-local, tailnet, and virtual interfaces.
func realLocalSubnets() []netip.Prefix {
	var prefixes []netip.Prefix
	cards, _ := net.Interfaces()
	for _, card := range cards {
		if !localInterface(card) {
			continue
		}
		addresses, _ := card.Addrs()
		for _, addr := range addresses {
			n, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			var (
				ip         netip.Addr
				ones, bits int
			)
			if ip4 := n.IP.To4(); ip4 != nil {
				ip, ok = netip.AddrFromSlice(ip4)
				if !ok {
					continue
				}
				ones, bits = n.Mask.Size()
				if bits == 128 && ones >= 96 {
					ones -= 96
					bits = 32
				}
				if bits != 32 || ones <= 0 {
					continue
				}
			} else {
				ip, ok = netip.AddrFromSlice(n.IP)
				if !ok || !ip.Is6() {
					continue
				}
				ones, bits = n.Mask.Size()
				if bits != 128 || ones <= 0 {
					continue
				}
			}
			if ip.IsLoopback() || ip.IsLinkLocalUnicast() || tailnet[0].Contains(ip) || tailnet[1].Contains(ip) {
				continue
			}
			prefixes = append(prefixes, netip.PrefixFrom(ip, ones).Masked())
		}
	}
	return prefixes
}

// isLocalLAN returns true only when r arrived directly from a real local interface subnet
// (never through the Cloudflare tunnel, local unix socket, loopback, or Tailscale).
func (a *Server) isLocalLAN(r *http.Request) bool {
	if fromInternet(r) || r.Context().Value(localKey{}) != nil {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
		return false
	}
	if tailnet[0].Contains(ip) || tailnet[1].Contains(ip) {
		return false
	}
	var subnets []netip.Prefix
	if a.LocalSubnets != nil {
		subnets = a.LocalSubnets()
	} else {
		subnets = realLocalSubnets()
	}
	for _, prefix := range subnets {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func (a *Server) getLocal(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	settings, err := a.Settings(r.Context())
	if err != nil {
		return err
	}
	var remote *string // a phone that was paired at home learns here how to come back from elsewhere
	if settings.Remote.Enabled && settings.Remote.Address != "" {
		remote = &settings.Remote.Address
	}
	list := []string{}
	if a.Fingerprint != "" {
		list = a.localAddresses()
	}
	return reply(w, 200, map[string]any{"addresses": list, "fingerprint": a.Fingerprint, "remote": remote})
}

type pushTarget struct {
	Kind        string `json:"kind"`
	Token       string `json:"token"`
	Environment string `json:"environment"`
}

var deviceToken = regexp.MustCompile(`^[0-9a-f]{64,200}$`)

func (a *Server) savePush(ctx context.Context, s *access.Session, p *pushTarget) error {
	if p == nil {
		return nil
	}
	if p.Environment == "" {
		p.Environment = "production"
	}
	p.Token = strings.ToLower(p.Token)
	if p.Kind != "apns" || !deviceToken.MatchString(p.Token) || p.Environment != "production" && p.Environment != "development" {
		return &model.Invalid{Code: "invalid", Field: "push", Message: "send kind apns, the device token as hex digits, and production or development"}
	}
	return a.Store.SetPush(ctx, store.Push{TokenID: s.TokenID, Kind: p.Kind, Address: p.Token, Environment: p.Environment})
}

func (a *Server) setPush(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in pushTarget
	if err := read(r, &in); err != nil {
		return err
	}
	if err := a.savePush(r.Context(), s, &in); err != nil {
		return err
	}
	return none(w)
}

func (a *Server) deletePush(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	if err := a.Store.DeletePush(r.Context(), s.TokenID); err != nil {
		return err
	}
	return none(w)
}
