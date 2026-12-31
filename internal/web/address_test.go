package web

import (
	"net"
	"strings"
	"testing"
)

func TestAddress(t *testing.T) {
	if got := Address(&net.TCPAddr{IP: net.IPv4(192, 168, 0, 7), Port: 80}); got != "http://192.168.0.7:80" {
		t.Error(got)
	}
	if got := Address(&net.TCPAddr{IP: net.IPv6unspecified, Port: 80}); strings.Contains(got, "::") || strings.Contains(got, "0.0.0.0") {
		t.Errorf("a phone can't open %s", got)
	}
}

func TestQR(t *testing.T) {
	out, err := QR(LoginLink("http://192.168.0.7:7788", "SECRET"))
	if lines := strings.Split(strings.TrimSpace(out), "\n"); err != nil || len(lines) < 15 || !strings.Contains(out, "█") {
		t.Errorf("%v\n%s", err, out)
	}
}
