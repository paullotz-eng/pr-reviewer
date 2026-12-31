package web

import (
	"net"
	"net/url"
	"strconv"
	"strings"

	"rsc.io/qr"
)

// Address is where a phone finds the server that listens on l: for a server on
// all addresses, the one this computer has on its network.
func Address(l *net.TCPAddr) string {
	ip := l.IP
	if ip.IsUnspecified() {
		ip = net.IPv4(127, 0, 0, 1)
		// Which address the default route uses. UDP: nothing is sent.
		if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
			ip = c.LocalAddr().(*net.UDPAddr).IP
			c.Close()
		}
	}
	return "http://" + net.JoinHostPort(ip.String(), strconv.Itoa(l.Port))
}

// LoginLink logs in by itself. The code is behind the #, so the browser keeps
// it out of requests; app.js enters it.
func LoginLink(address, code string) string { return address + "/login#" + url.QueryEscape(code) }

// QR draws text as a QR code for the terminal, two rows per line. It sets both
// colours, so it also scans on a dark background.
func QR(text string) (string, error) {
	c, err := qr.Encode(text, qr.L)
	if err != nil {
		return "", err
	}
	const margin = 4 // what scanners expect around it
	var b strings.Builder
	for y := -margin; y < c.Size+margin; y += 2 {
		b.WriteString("\x1b[38;5;16;48;5;231m")
		for x := -margin; x < c.Size+margin; x++ {
			switch top, bottom := c.Black(x, y), c.Black(x, y+1); { // white outside the code
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString("\x1b[0m\n")
	}
	return b.String(), nil
}
