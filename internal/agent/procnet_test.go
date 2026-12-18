package agent

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func loadSockets(t *testing.T, files ...string) []Socket {
	t.Helper()
	var all []Socket
	for _, f := range files {
		fh, err := os.Open("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		socks, err := ParseProcNet(fh)
		fh.Close()
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		all = append(all, socks...)
	}
	return all
}

func TestParseProcNetDecodesAddresses(t *testing.T) {
	socks := loadSockets(t, "tcp", "tcp6")
	if len(socks) != 15 {
		t.Fatalf("got %d sockets, want 15", len(socks))
	}
	cases := []struct {
		i             int
		local, remote string
		lport, rport  int
		state         uint8
	}{
		{0, "0.0.0.0", "0.0.0.0", 3100, 0, StateListen},
		{1, "127.0.0.1", "0.0.0.0", 41394, 0, StateListen},
		{4, "10.89.0.2", "10.89.0.1", 3100, 54000, StateEstablished},
		{8, "10.89.0.2", "140.82.58.4", 45056, 443, StateEstablished},
		{12, "::1", "::", 9229, 0, StateListen},
		{14, "10.89.0.2", "10.89.0.1", 3100, 54016, StateEstablished}, // v4-mapped
	}
	for _, c := range cases {
		s := socks[c.i]
		if s.LocalIP.String() != c.local || s.RemoteIP.String() != c.remote ||
			s.LocalPort != c.lport || s.RemotePort != c.rport || s.State != c.state {
			t.Errorf("socket %d = %+v, want %s:%d -> %s:%d st %x", c.i, s, c.local, c.lport, c.remote, c.rport, c.state)
		}
	}
}

func TestParseProcNetRejectsBadAddress(t *testing.T) {
	fh, err := os.Open("testdata/tcp-bad")
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := ParseProcNet(fh); err == nil {
		t.Fatal("want error for malformed address")
	}
}

func TestParseProcNetEmpty(t *testing.T) {
	socks, err := ParseProcNet(strings.NewReader(""))
	if err != nil || len(socks) != 0 {
		t.Fatalf("got %v, %v", socks, err)
	}
}

func TestListeningPorts(t *testing.T) {
	cases := []struct {
		name    string
		files   []string
		exclude []int
		want    []int
	}{
		{"v4+v6 dedup, loopback and IDE excluded", []string{"tcp", "tcp6"}, []int{3100}, []int{3000, 5173, 8080}},
		{"extra exclusion", []string{"tcp", "tcp6"}, []int{3100, 8080}, []int{3000, 5173}},
		{"idle container", []string{"tcp-idle"}, []int{3100}, []int{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ListeningPorts(loadSockets(t, c.files...), c.exclude)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestEditorClients(t *testing.T) {
	cases := []struct {
		name  string
		files []string
		port  int
		want  int
	}{
		{"two v4 + one v6, time-wait ignored", []string{"tcp", "tcp6"}, 3100, 3},
		{"v4 only", []string{"tcp"}, 3100, 2},
		{"no clients", []string{"tcp-idle"}, 3100, 0},
		{"other port", []string{"tcp"}, 3200, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := EditorClients(loadSockets(t, c.files...), c.port); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}

func TestPortTraffic(t *testing.T) {
	cases := []struct {
		name  string
		files []string
		ports []int
		want  bool
	}{
		{"external conn to 3000", []string{"tcp"}, []int{3000, 8080}, true},
		{"only loopback conn to 3000", []string{"tcp-idle"}, []int{3000}, false},
		{"IDE conns are not port traffic", []string{"tcp"}, []int{8080}, false},
		{"no ports", []string{"tcp"}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := PortTraffic(loadSockets(t, c.files...), c.ports); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}
