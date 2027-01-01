package dnsproxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/miekg/dns"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const dnsTTL = 4

const (
	arpaV4 = ".in-addr.arpa."
	arpaV6 = ".ip6.arpa."
)

type RRs []dns.RR

func SupportedType(qType uint16) bool {
	switch qType {
	case dns.TypeA, dns.TypeAAAA, dns.TypePTR, dns.TypeCNAME, dns.TypeMX, dns.TypeNS, dns.TypeSRV, dns.TypeTXT:
		return true
	default:
		return false
	}
}

func writeRR(rr dns.RR, bf *strings.Builder) {
	switch rr := rr.(type) {
	case *dns.A:
		bf.WriteString(rr.A.String())
	case *dns.AAAA:
		bf.WriteString(rr.AAAA.String())
	case *dns.PTR:
		bf.WriteString(rr.Ptr)
	case *dns.CNAME:
		bf.WriteString(rr.Target)
	case *dns.MX:
		fmt.Fprintf(bf, "%s(pref %d)", rr.Mx, rr.Preference)
	case *dns.NS:
		bf.WriteString(rr.Ns)
	case *dns.SRV:
		fmt.Fprintf(bf, "%s(port %d, prio %d, weight %d)", rr.Target, rr.Port, rr.Priority, rr.Weight)
	case *dns.TXT:
		bf.WriteString(strings.Join(rr.Txt, ","))
	default:
		bf.WriteString(rr.String())
	}
}

func (a RRs) PruneEmptyNames() RRs {
	return slices.DeleteFunc(a, IsEmptyName)
}

func IsEmptyName(rr dns.RR) bool {
	switch rr := rr.(type) {
	case *dns.A:
		return len(rr.A) == 0
	case *dns.AAAA:
		return len(rr.AAAA) == 0
	}
	return false
}

func (a RRs) String() string {
	if len(a) == 0 {
		return "EMPTY"
	}
	bf := strings.Builder{}
	bf.WriteByte('[')
	for i, rr := range a {
		if i > 0 {
			bf.WriteByte(',')
		}
		writeRR(rr, &bf)
	}
	bf.WriteByte(']')
	return bf.String()
}

func nibbleToInt(v string) (uint8, bool) {
	if len(v) != 1 {
		return 0, false
	}
	hd := v[0]
	if hd >= '0' && hd <= '9' {
		return hd - '0', true
	}
	if hd >= 'A' && hd <= 'F' {
		return 10 + hd - 'A', true
	}
	if hd >= 'a' && hd <= 'f' {
		return 10 + hd - 'a', true
	}
	return 0, false
}

func PtrAddress(addr string) (netip.Addr, error) {
	a, err := netip.ParseAddr(addr)
	switch {
	case err == nil:
		return a, nil
	case strings.HasSuffix(addr, arpaV4):
		ix := addr[0 : len(addr)-len(arpaV4)]
		if a, err := netip.ParseAddr(ix); err == nil && a.Is4() {
			ip := a.As4()
			ip0 := ip[0]
			ip1 := ip[1]
			ip[0] = ip[3]
			ip[1] = ip[2]
			ip[2] = ip1
			ip[3] = ip0
			return netip.AddrFrom4(ip), nil
		}
		return a, fmt.Errorf("%q is not a valid IP (v4) prefixing .in-addr.arpa", ix)
	case strings.HasSuffix(addr, arpaV6):
		hds := strings.Split(addr[0:len(addr)-len(arpaV6)], ".")
		if len(hds) != 32 {
			return a, errors.New("expected 32 nibbles to prefix .ip6.arpa")
		}
		ip := [16]byte{}
		odd := false
		for i, nb := range hds {
			d, ok := nibbleToInt(nb)
			if !ok {
				return a, errors.New("expected 32 nibbles to prefix .ip6.arpa")
			}
			b := 15 - i>>1
			if odd {
				ip[b] |= d << 4
			} else {
				ip[b] = d
			}
			odd = !odd
		}
		return netip.AddrFrom16(ip), nil
	default:
		return a, fmt.Errorf("%q is neither a valid IP-address or a valid reverse notation", addr)
	}
}

func NewHeader(qName string, qType uint16) dns.RR_Header {
	return dns.RR_Header{Name: qName, Rrtype: qType, Class: dns.ClassINET, Ttl: dnsTTL}
}

func MakeDNSError(err error) (int, error) {
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return dns.RcodeNameError, status.Error(codes.DeadlineExceeded, err.Error())
	case errors.Is(err, context.Canceled):
		return dns.RcodeNameError, status.Error(codes.Canceled, err.Error())
	case errors.As(err, &dnsErr):
		switch {
		case dnsErr.IsNotFound:
			return dns.RcodeNameError, nil
		case dnsErr.IsTemporary:
			return dns.RcodeNameError, status.Error(codes.Unavailable, dnsErr.Error())
		case dnsErr.IsTimeout:
			return dns.RcodeNameError, status.Error(codes.DeadlineExceeded, dnsErr.Error())
		}
	}
	return dns.RcodeServerFailure, status.Error(codes.Internal, err.Error())
}

func makeError(err error) (RRs, int, error) {
	rCode, err := MakeDNSError(err)
	return nil, rCode, err
}
