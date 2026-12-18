package imagegc

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"webforge/internal/core"
)

type fakeEngine struct {
	images  []Image
	removed []string
}

func (e *fakeEngine) ListImages(context.Context) ([]Image, error) { return e.images, nil }
func (e *fakeEngine) RemoveImage(_ context.Context, ref string) error {
	e.removed = append(e.removed, ref)
	return nil
}

type fakeStore struct {
	wss     []core.Workspace
	configs map[int64][]byte
}

func (s *fakeStore) Workspaces(context.Context, int64) ([]core.Workspace, error) {
	return s.wss, nil
}
func (s *fakeStore) Config(_ context.Context, id int64) ([]byte, []byte, string, error) {
	c, ok := s.configs[id]
	if !ok {
		return nil, nil, "", core.ErrNotFound
	}
	return c, nil, "", nil
}

func cfgJSON(t *testing.T, builtImage string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]string{"built_image": builtImage})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func img(tags ...string) Image {
	return Image{ID: "sha256:x", Tags: tags, Created: time.Now().Add(-48 * time.Hour)}
}

func TestRunRemovesOnlyOrphans(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour)
	eng := &fakeEngine{images: []Image{
		{ID: "1", Tags: []string{"localhost/webforge-prebuild-aaa:latest"}, Created: old},
		{ID: "2", Tags: []string{"localhost/webforge-prebuild-bbb:latest"}, Created: old},
		{ID: "3", Tags: []string{"localhost/webforge-ws-7:latest"}, Created: old},
		{ID: "4", Tags: []string{"localhost/webforge-ws-8:latest"}, Created: old},                // kept: in use
		{ID: "5", Tags: []string{"docker.io/library/alpine:latest"}, Created: old},               // not ours
		{ID: "6", Tags: []string{"localhost/webforge-prebuild-ccc:latest"}, Created: time.Now()}, // too young
	}}
	st := &fakeStore{
		wss: []core.Workspace{
			{ID: 1, State: core.StateRunning},
			{ID: 2, State: core.StateDeleted}, // its image is not kept
			{ID: 3, State: core.StateStopped},
		},
		configs: map[int64][]byte{
			1: cfgJSON(t, "localhost/webforge-ws-8:latest"),
			3: cfgJSON(t, "localhost/webforge-ws-8:latest"),
		},
	}
	res, err := Run(context.Background(), eng, st, Options{Prefix: "webforge-"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"localhost/webforge-prebuild-aaa:latest": true,
		"localhost/webforge-prebuild-bbb:latest": true,
		"localhost/webforge-ws-7:latest":         true,
	}
	if len(eng.removed) != len(want) {
		t.Fatalf("removed = %v", eng.removed)
	}
	for _, r := range eng.removed {
		if !want[r] {
			t.Errorf("unexpected removal %s", r)
		}
	}
	if res.Scanned != 6 {
		t.Errorf("scanned = %d", res.Scanned)
	}
}

func TestRunKeepsImagesOfDeletedWorkspaceOut(t *testing.T) {
	// A deleted workspace's built_image must NOT be kept.
	eng := &fakeEngine{images: []Image{img("localhost/webforge-ws-9:latest")}}
	st := &fakeStore{
		wss:     []core.Workspace{{ID: 9, State: core.StateDeleted}},
		configs: map[int64][]byte{9: cfgJSON(t, "localhost/webforge-ws-9:latest")},
	}
	if _, err := Run(context.Background(), eng, st, Options{Prefix: "webforge-"}); err != nil {
		t.Fatal(err)
	}
	if len(eng.removed) != 1 || eng.removed[0] != "localhost/webforge-ws-9:latest" {
		t.Errorf("removed = %v", eng.removed)
	}
}

func TestRunHonorsCustomPrefix(t *testing.T) {
	eng := &fakeEngine{images: []Image{
		img("localhost/custom-prebuild-aaa:latest"),
		img("localhost/webforge-prebuild-bbb:latest"),
	}}
	st := &fakeStore{}
	_, err := Run(context.Background(), eng, st, Options{Prefix: "custom-"})
	if err != nil {
		t.Fatal(err)
	}
	if len(eng.removed) != 1 || eng.removed[0] != "localhost/custom-prebuild-aaa:latest" {
		t.Errorf("removed = %v", eng.removed)
	}
}
