package dnsproxy

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPtrAddress_v4(t *testing.T) {
	ip, err := PtrAddress("32.127.168.192.in-addr.arpa.")
	require.NoError(t, err)
	require.Equal(t, netip.AddrFrom4([4]byte{192, 168, 127, 32}), ip)
}

func TestPtrAddress_v6(t *testing.T) {
	ip, err := PtrAddress("b.a.9.8.7.6.5.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6.arpa.")
	require.NoError(t, err)
	require.Equal(t, netip.MustParseAddr("2001:db8::567:89ab"), ip)
}
