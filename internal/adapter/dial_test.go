package adapter

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// The dialer hands the predicate the address a connection is about to be made
// to, as host:port with the name already resolved. Each row is one such
// address, so the table is the same question the dialer asks.
func TestRefuseDestination(t *testing.T) {
	refused := []string{
		// Link-local, in both families, with and without a zone.
		"169.254.169.254:80",
		"169.254.0.1:443",
		"[fe80::1]:80",
		"[fe80::1%en0]:80",
		// A mapped address is the IPv4 address it wraps.
		"[::ffff:169.254.169.254]:80",
		"[::ffff:100.100.100.200]:80",
		// Multicast and unspecified.
		"224.0.0.1:80",
		"[ff02::1]:80",
		"0.0.0.0:80",
		"[::]:80",
		// Cloud metadata outside the link-local range.
		"100.100.100.200:80",
		"[fd00:ec2::254]:80",
		// A zone names the interface an address is reached through, not a
		// different host, so a zoned spelling of a refused address is refused too.
		"[::%en0]:80",
		"[fd00:ec2::254%en0]:80",
		// Secondary IPv6 transition prefixes matching imagefetch.go:
		// RFC 8215 local NAT64, deprecated IPv4-compatible, IPv4-translated, Teredo.
		"[64:ff9b:1::a9fe:a9fe]:80",
		"[64:ff9b:1::808:808]:443",
		"[64:ff9b:1::808:808%en0]:443",
		"[::a9fe:a9fe]:80",
		"[::7f00:1]:80",
		"[::a9fe:a9fe%en0]:80",
		"[::ffff:0:169.254.169.254]:80",
		"[::ffff:0:10.0.0.1]:80",
		"[2001::1]:80",
		"[2001:0:4136:e378:8000:63bf:3fff:fdd2]:443",
		"[2001::1%en0]:80",
		// An address that cannot be read is refused rather than guessed at.
		"not-an-address:80",
	}
	allowed := []string{
		// Local providers are a legitimate base URL, and NormalizeBaseURL admits
		// plain http to loopback on purpose.
		"127.0.0.1:11434",
		"[::1]:11434",
		"10.0.0.5:8080",
		"192.168.1.20:8000",
		"172.16.0.9:8000",
		"[fd00::1]:8000",
		// Only the metadata address itself is refused, not its neighbours. The
		// CGNAT range is also what Tailscale hands out, and operators run
		// providers on it.
		"100.101.102.103:11434",
		"100.100.100.201:80",
		// Ordinary public addresses (including 2001:4860::/32, which is NOT Teredo 2001:0000::/32).
		"93.184.216.34:443",
		"[2606:2800:220:1:248:1893:25c8:1946]:443",
		"[2001:4860:4860::8888]:443",
	}

	for _, address := range refused {
		err := refuseDestination("tcp", address, nil)
		if !errors.Is(err, errDestinationRefused) {
			t.Errorf("%s: err = %v, want a refused destination", address, err)
		}
	}
	for _, address := range allowed {
		if err := refuseDestination("tcp", address, nil); err != nil {
			t.Errorf("%s: refused with %v, want it allowed", address, err)
		}
	}
}

func TestEmbeddedIPv4Extraction(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"64:ff9b::a9fe:a9fe", "169.254.169.254", true},
		{"2002:a9fe:a9fe::1", "169.254.169.254", true},
		{"::a9fe:a9fe", "169.254.169.254", true},
		{"::ffff:0:a9fe:a9fe", "169.254.169.254", true},
		// Teredo: 0x56015601 bitwise-inverted = 0xa9fea9fe = 169.254.169.254
		{"2001:0:4136:e378:8000:63bf:5601:5601", "169.254.169.254", true},
		{"::1", "", false},
		{"::", "", false},
		{"2001:4860:4860::8888", "", false},
	}
	for _, tc := range cases {
		got, ok := EmbeddedIPv4(netip.MustParseAddr(tc.raw))
		if ok != tc.ok || (ok && got.String() != tc.want) {
			t.Errorf("EmbeddedIPv4(%s) = (%v, %v), want (%s, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

// The refusal happens between creating the socket and connecting it, so a
// literal address fails at once and no packet is sent. The test therefore does
// not depend on the network: it asserts how fast the failure arrives and what
// it says.
func TestProviderClientRefusesMetadataDial(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	start := time.Now()
	_, err := testRegistry().ListModels(ctx, Provider{
		Kind:    KindOpenAI,
		BaseURL: "http://169.254.169.254:80",
		APIKey:  "sk-test-0123456789abcdef",
	})
	elapsed := time.Since(start)

	if !errors.Is(err, errDestinationRefused) {
		t.Fatalf("dial to the metadata address: err = %v, want a refused destination", err)
	}
	if !strings.Contains(err.Error(), "destination refused: 169.254.169.254 is a link-local address") {
		t.Errorf("the error does not read as a refusal: %v", err)
	}
	var upstream *Error
	if !errors.As(err, &upstream) || upstream.Kind != ErrorNetwork {
		t.Fatalf("want a network error, got %v", err)
	}
	if !strings.Contains(upstream.Message, "refused") {
		t.Errorf("the message does not say the address was refused: %q", upstream.Message)
	}
	if elapsed > 2*time.Second {
		t.Errorf("the refusal took %v; it should not wait on the network", elapsed)
	}
}
