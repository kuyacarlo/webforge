package secretbox

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func newKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSealOpenRoundTrip(t *testing.T) {
	b, err := New(newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"", "ghp_supersecret", strings.Repeat("x", 4096)} {
		ct, err := b.Seal([]byte(msg))
		if err != nil {
			t.Fatal(err)
		}
		if msg != "" && bytes.Contains(ct, []byte(msg)) {
			t.Fatal("ciphertext contains plaintext")
		}
		pt, err := b.Open(ct)
		if err != nil {
			t.Fatal(err)
		}
		if string(pt) != msg {
			t.Fatalf("got %q want %q", pt, msg)
		}
	}
}

func TestSealIsRandomized(t *testing.T) {
	b, _ := New(newKey(t))
	a1, _ := b.Seal([]byte("same"))
	a2, _ := b.Seal([]byte("same"))
	if bytes.Equal(a1, a2) {
		t.Fatal("two seals of the same plaintext are identical (nonce reuse)")
	}
}

func TestOpenRejectsTamperingAndWrongKey(t *testing.T) {
	b, _ := New(newKey(t))
	other, _ := New(newKey(t))
	ct, _ := b.Seal([]byte("token"))

	bad := append([]byte(nil), ct...)
	bad[len(bad)-1] ^= 1
	if _, err := b.Open(bad); err == nil {
		t.Error("tampered ciphertext opened")
	}
	if _, err := other.Open(ct); err == nil {
		t.Error("opened with wrong key")
	}
	if _, err := b.Open(ct[:5]); err == nil {
		t.Error("short ciphertext opened")
	}
	if _, err := b.Open(nil); err == nil {
		t.Error("nil ciphertext opened")
	}
}

func TestNewRejectsBadKeys(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33, 64} {
		if _, err := New(make([]byte, n)); err == nil {
			t.Errorf("accepted %d-byte key", n)
		}
	}
}

func TestFromEnv(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(newKey(t))
	cases := []struct {
		val string
		ok  bool
	}{
		{good, true},
		{"  " + good + "\n", true},
		{"", false},
		{"not base64!!", false},
		{base64.StdEncoding.EncodeToString(make([]byte, 16)), false},
	}
	for _, c := range cases {
		_, err := FromEnv(func(k string) string {
			if k != EnvKey {
				t.Fatalf("read unexpected env %s", k)
			}
			return c.val
		})
		if (err == nil) != c.ok {
			t.Errorf("FromEnv(%q) err=%v, want ok=%v", c.val, err, c.ok)
		}
		if err != nil && c.val != "" && strings.Contains(err.Error(), c.val) {
			t.Errorf("error leaks key material: %v", err)
		}
	}
}

// Printing a Box in any form must never reveal key bytes.
func TestBoxDoesNotLeakWhenFormatted(t *testing.T) {
	key := newKey(t)
	b, _ := New(key)
	var logBuf bytes.Buffer
	slog.New(slog.NewTextHandler(&logBuf, nil)).Info("box", "box", b)
	outs := []string{
		fmt.Sprint(b), fmt.Sprintf("%v %+v %#v %s %q %x", b, b, b, b, b, b),
		fmt.Sprintf("%v %+v", *b, *b), logBuf.String(),
	}
	needles := []string{
		string(key), base64.StdEncoding.EncodeToString(key),
		fmt.Sprintf("%x", key), fmt.Sprint(key),
	}
	for _, o := range outs {
		for _, n := range needles {
			if strings.Contains(o, n) {
				t.Fatalf("formatted box leaks key: %q", o)
			}
		}
	}
}
