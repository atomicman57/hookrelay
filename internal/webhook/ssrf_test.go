package webhook

import (
	"errors"
	"net/netip"
	"testing"
)

func TestBlocked(t *testing.T) {
	tests := []struct {
		ip          string
		strict, dev bool // blocked in production mode / with AllowInsecureTargets
	}{
		{"93.184.216.34", false, false},      // public v4
		{"2606:2800:220:1::1", false, false}, // public v6
		{"8.8.8.8", false, false},
		{"127.0.0.1", true, false},
		{"127.255.0.9", true, false},
		{"::1", true, false},
		{"10.1.2.3", true, false},
		{"172.16.0.1", true, false},
		{"172.31.255.255", true, false},
		{"172.32.0.1", false, false}, // just outside 172.16/12
		{"192.168.1.1", true, false},
		{"100.64.0.1", true, false}, // CGNAT
		{"fd00:ec2::254", true, false},
		{"169.254.169.254", true, true}, // metadata: always blocked
		{"169.254.0.1", true, true},
		{"fe80::1", true, true},
		{"0.0.0.0", true, true},
		{"::", true, true},
		{"224.0.0.1", true, true},
		{"ff02::1", true, true},
		{"255.255.255.255", true, true},
		{"::ffff:127.0.0.1", true, false},      // v4-mapped loopback
		{"::ffff:169.254.169.254", true, true}, // v4-mapped metadata
		{"::ffff:93.184.216.34", false, false}, // v4-mapped public
	}
	for _, tt := range tests {
		ip := netip.MustParseAddr(tt.ip)
		if got := Blocked(ip, false); got != tt.strict {
			t.Errorf("Blocked(%s, strict) = %v, want %v", tt.ip, got, tt.strict)
		}
		if got := Blocked(ip, true); got != tt.dev {
			t.Errorf("Blocked(%s, allowPrivate) = %v, want %v", tt.ip, got, tt.dev)
		}
	}
	if !Blocked(netip.Addr{}, true) {
		t.Error("invalid addr must be blocked")
	}
}

func TestDialControl(t *testing.T) {
	strict := DialControl(false)
	for addr, wantBlocked := range map[string]bool{
		"93.184.216.34:443":  false,
		"127.0.0.1:8080":     true,
		"[::1]:443":          true,
		"169.254.169.254:80": true,
		"not-an-address":     true,
	} {
		err := strict("tcp", addr, nil)
		if (err != nil) != wantBlocked {
			t.Errorf("control(%s) = %v, want blocked=%v", addr, err, wantBlocked)
		}
		if err != nil && !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("control(%s) error does not wrap ErrBlockedAddress: %v", addr, err)
		}
	}
	if err := DialControl(true)("tcp", "127.0.0.1:8080", nil); err != nil {
		t.Errorf("dev mode should allow loopback: %v", err)
	}
}
