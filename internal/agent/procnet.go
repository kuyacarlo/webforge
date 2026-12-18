// Package agent is the in-workspace side of WebForge: it reads the container's
// /proc and /dev/pts, builds a core.Heartbeat and posts it to the API.
package agent

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
)

// TCP states as printed in /proc/net/tcp (include/net/tcp_states.h).
const (
	StateEstablished uint8 = 0x01
	StateListen      uint8 = 0x0A
)

// Socket is one row of /proc/net/tcp or /proc/net/tcp6.
type Socket struct {
	LocalIP    net.IP
	LocalPort  int
	RemoteIP   net.IP
	RemotePort int
	State      uint8
}

// ParseProcNet parses /proc/net/tcp or /proc/net/tcp6 content. The header
// line and blank lines are skipped; a malformed row is an error.
func ParseProcNet(r io.Reader) ([]Socket, error) {
	var out []Socket
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || !strings.HasSuffix(f[0], ":") {
			continue // header or blank
		}
		lip, lport, err := parseAddr(f[1])
		if err != nil {
			return nil, fmt.Errorf("local %q: %w", f[1], err)
		}
		rip, rport, err := parseAddr(f[2])
		if err != nil {
			return nil, fmt.Errorf("remote %q: %w", f[2], err)
		}
		st, err := strconv.ParseUint(f[3], 16, 8)
		if err != nil {
			return nil, fmt.Errorf("state %q: %w", f[3], err)
		}
		out = append(out, Socket{lip, lport, rip, rport, uint8(st)})
	}
	return out, sc.Err()
}

// parseAddr decodes "IP:PORT" where IP is 8 or 32 hex chars made of 32-bit
// words in host (little-endian) order and PORT is big-endian hex.
func parseAddr(s string) (net.IP, int, error) {
	ipHex, portHex, ok := strings.Cut(s, ":")
	if !ok || (len(ipHex) != 8 && len(ipHex) != 32) {
		return nil, 0, fmt.Errorf("bad address")
	}
	raw, err := hex.DecodeString(ipHex)
	if err != nil {
		return nil, 0, err
	}
	ip := make(net.IP, len(raw))
	for i := 0; i < len(raw); i += 4 {
		binary.LittleEndian.PutUint32(ip[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return nil, 0, err
	}
	return ip, int(port), nil
}

// ListeningPorts returns sorted, de-duplicated ports in LISTEN state, skipping
// loopback-only listeners (the proxy cannot reach them, and the IDE opens
// several internally) and any port in exclude.
func ListeningPorts(socks []Socket, exclude []int) []int {
	out := []int{}
	for _, s := range socks {
		if s.State != StateListen || s.LocalIP.IsLoopback() || slices.Contains(exclude, s.LocalPort) {
			continue
		}
		if !slices.Contains(out, s.LocalPort) {
			out = append(out, s.LocalPort)
		}
	}
	slices.Sort(out)
	return out
}

// EditorClients counts established connections into the IDE port. Each open
// browser tab holds at least one websocket through the proxy.
func EditorClients(socks []Socket, idePort int) int {
	n := 0
	for _, s := range socks {
		if s.State == StateEstablished && s.LocalPort == idePort {
			n++
		}
	}
	return n
}

// PortTraffic reports whether any non-loopback peer holds an established
// connection to one of ports, i.e. someone is using a forwarded port now.
func PortTraffic(socks []Socket, ports []int) bool {
	for _, s := range socks {
		if s.State == StateEstablished && !s.RemoteIP.IsLoopback() && slices.Contains(ports, s.LocalPort) {
			return true
		}
	}
	return false
}
