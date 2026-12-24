package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"webforge/internal/engine"
	"webforge/internal/imagegc"
	"webforge/internal/provider/providertest"
	"webforge/internal/store"
)

// prebuildConfig is the platform layer for the prebuild checks: a second size
// for the user-layer key change (PB-3), quota for the concurrent creates
// (PB-4) and a long idle timeout so the reaper leaves checked workspaces alone.
const prebuildConfig = `defaults:
  image: docker.io/library/debian:bookworm-slim
  features: []
  ide: openvscode-server
locked:
  resources:
    sizes:
      small: { cpu: 1, memory: 1Gi, disk: 10Gi }
      medium: { cpu: 2, memory: 1536Mi, disk: 10Gi }
    maxPerUser: 10
  idleTimeout: 30m
  network: isolated
  portVisibility: { default: private, max: org }
  runArgs: deny
overlay:
  devcontainer: true
  allowFeatures: ["ghcr.io/devcontainers/*"]
`

// appMainDevcontainer and appAltDevcontainer differ only in containerEnv, so
// the two branches yield different prebuild keys without pulling another base
// image. stormDevcontainer is a third key for the concurrent-create check.
const (
	appMainDevcontainer = `{
  "image": "docker.io/library/debian:bookworm-slim",
  "containerEnv": {"APP_RELEASE": "v1"},
  "postCreateCommand": "echo created > .wf-created"
}
`
	appAltDevcontainer = `{
  "image": "docker.io/library/debian:bookworm-slim",
  "containerEnv": {"APP_RELEASE": "v2"},
  "postCreateCommand": "echo created > .wf-created"
}
`
	stormDevcontainer = `{
  "image": "docker.io/library/debian:bookworm-slim",
  "containerEnv": {"STORM_REPO": "1"}
}
`
)

// TestPrebuildE2E covers the prebuild path from handoff/95-E9-prebuilds.md
// PB-1..6 against the real binary, Podman and Postgres: shared images across
// workspaces, misses on config/user-layer changes, single-flight under
// concurrent creates, secrets kept out of the image, and image GC.
func TestPrebuildE2E(t *testing.T) {
	e := newE2E(t, prebuildConfig, func(fake *providertest.Fake, gitRoot string) {
		appFiles := func(dc string) map[string]string {
			return map[string]string{"README.md": "# app\n", ".devcontainer/devcontainer.json": dc}
		}
		makeRepoBranches(t, gitRoot, "acme/app",
			repoBranch{"main", appFiles(appMainDevcontainer)},
			repoBranch{"alt", appFiles(appAltDevcontainer)},
		)
		makeRepo(t, gitRoot, "acme/storm", map[string]string{
			"README.md": "# storm\n", ".devcontainer/devcontainer.json": stormDevcontainer,
		})
		fake.Repos = []providertest.Repo{
			{FullName: "acme/app", DefaultBranch: "main", Private: true, Branches: []string{"main", "alt"},
				Files: map[string]string{
					"main:.devcontainer/devcontainer.json": appMainDevcontainer,
					"alt:.devcontainer/devcontainer.json":  appAltDevcontainer,
				}},
			{FullName: "acme/storm", DefaultBranch: "main", Private: true, Branches: []string{"main"},
				Files: map[string]string{"main:.devcontainer/devcontainer.json": stormDevcontainer}},
		}
	})
	h, fake := e.h, e.fake
	owner := h.signIn(fake, "octo")
	other := h.signIn(fake, "hubot")
	provID := h.providerID(owner)
	otherProvID := h.providerID(other)

	const (
		ownerSecret = "e2e-secret-owner-4f9a2c"
		otherSecret = "e2e-secret-hubot-7c31be"
	)

	report := map[string]string{}
	check := func(item string, fn func() error) {
		if err := fn(); err != nil {
			report[item] = "FAIL: " + err.Error()
			t.Errorf("%s: %v", item, err)
		} else {
			report[item] = "PASS"
		}
	}

	// Secrets exist before any build so every prebuild below is built with
	// them configured; hubot's user default is the medium size.
	if code, body := h.form(owner, "/settings/secrets", url.Values{"name": {"E2E_API_TOKEN"}, "value": {ownerSecret}}); code != http.StatusOK {
		t.Fatalf("add owner secret = %d %.200q", code, body)
	}
	if code, body := h.form(other, "/settings/secrets", url.Values{"name": {"HUBOT_API_TOKEN"}, "value": {otherSecret}}); code != http.StatusOK {
		t.Fatalf("add hubot secret = %d %.200q", code, body)
	}
	if code, body := h.form(other, "/settings/defaults", url.Values{"default_size": {"medium"}}); code != http.StatusOK {
		t.Fatalf("save hubot defaults = %d %.200q", code, body)
	}

	// PB-1: the first workspace builds the prebuild, the second reuses it.
	wsA := mustCreate(t, h, owner, provID, "acme/app", "main", "small")
	h.waitState(owner, wsA.ID, "running", 15*time.Minute)
	wsB := mustCreate(t, h, owner, provID, "acme/app", "main", "small")
	h.waitState(owner, wsB.ID, "running", 15*time.Minute)
	imgA, imgB := e.builtImage(wsA.ID), e.builtImage(wsB.ID)

	check("PB-1 second workspace reuses the prebuild without building", func() error {
		if !strings.HasPrefix(imgA, "localhost/"+prefix+"prebuild-") {
			return fmt.Errorf("image A = %q, want a shared prebuild tag", imgA)
		}
		if imgB != imgA {
			return fmt.Errorf("image B = %q, want A's %q", imgB, imgA)
		}
		idA, idB := inspect(t, wsA.Name, "{{.Image}}"), inspect(t, wsB.Name, "{{.Image}}")
		if idA == "" || idA != idB {
			return fmt.Errorf("container images %q and %q", idA, idB)
		}
		logA, logB := e.buildLog(wsA.ID), e.buildLog(wsB.ID)
		if !strings.Contains(logA, "@devcontainers/cli") {
			return fmt.Errorf("A's log has no devcontainer CLI build output")
		}
		if strings.Contains(logB, "@devcontainers/cli") {
			return fmt.Errorf("B's log ran the devcontainer CLI build")
		}
		if !strings.Contains(logB, "using prebuild ") {
			return fmt.Errorf("B's log has no prebuild reuse line:\n%s", tail(logB, 12))
		}
		if d := stepSeconds(logB, "build image", "install features"); d < 0 || d > 2 {
			return fmt.Errorf("B's build-image step took %ds (want the reuse path, no build)", d)
		}
		if out := execIn(t, wsB.Name, "sh", "-c", "cat /workspaces/app/.wf-created"); !strings.Contains(out, "created") {
			return fmt.Errorf("postCreate did not run on the hit: %q", out)
		}
		if out := execIn(t, wsB.Name, "sh", "-c", "test -f /workspaces/app/README.md && echo present"); !strings.Contains(out, "present") {
			return fmt.Errorf("repo not cloned on the hit: %q", out)
		}
		return nil
	})

	// PB-2: the alt branch carries a different devcontainer.json.
	wsAlt := mustCreate(t, h, owner, provID, "acme/app", "alt", "small")
	h.waitState(owner, wsAlt.ID, "running", 15*time.Minute)
	imgAlt := e.builtImage(wsAlt.ID)

	check("PB-2 a different branch config misses and builds its own prebuild", func() error {
		if imgAlt == imgA || !strings.HasPrefix(imgAlt, "localhost/"+prefix+"prebuild-") {
			return fmt.Errorf("alt image = %q, want a new prebuild tag (A had %q)", imgAlt, imgA)
		}
		logAlt := e.buildLog(wsAlt.ID)
		if strings.Contains(logAlt, "using prebuild") || !strings.Contains(logAlt, "@devcontainers/cli") {
			return fmt.Errorf("alt build did not run the CLI:\n%s", tail(logAlt, 12))
		}
		if out := strings.TrimSpace(execIn(t, wsAlt.Name, "printenv", "APP_RELEASE")); out != "v2" {
			return fmt.Errorf("alt APP_RELEASE = %q, want v2", out)
		}
		if st := h.state(owner, wsA.ID); st != "running" {
			return fmt.Errorf("workspace A state = %s after the alt build", st)
		}
		if idA, idAlt := inspect(t, wsA.Name, "{{.Image}}"), inspect(t, wsAlt.Name, "{{.Image}}"); idA == idAlt {
			return fmt.Errorf("A and alt share image id %q", idA)
		}
		if out := strings.TrimSpace(execIn(t, wsA.Name, "printenv", "APP_RELEASE")); out != "v1" {
			return fmt.Errorf("A APP_RELEASE = %q, want v1", out)
		}
		return nil
	})

	// PB-3: the user layer (here hubot's default size medium) changes the key.
	wsOther := mustCreate(t, h, other, otherProvID, "acme/app", "main", "medium")
	h.waitState(other, wsOther.ID, "running", 15*time.Minute)
	imgOther := e.builtImage(wsOther.ID)

	check("PB-3 a different user-layer size misses and never shares the key", func() error {
		if imgOther == imgA || imgOther == imgAlt || !strings.HasPrefix(imgOther, "localhost/"+prefix+"prebuild-") {
			return fmt.Errorf("hubot image = %q, want its own prebuild tag", imgOther)
		}
		logOther := e.buildLog(wsOther.ID)
		if strings.Contains(logOther, "using prebuild") || !strings.Contains(logOther, "@devcontainers/cli") {
			return fmt.Errorf("hubot build reused a prebuild:\n%s", tail(logOther, 12))
		}
		if nano := inspect(t, wsOther.Name, "{{.HostConfig.NanoCpus}}"); nano != "2000000000" {
			return fmt.Errorf("hubot NanoCpus = %s, want 2 CPUs", nano)
		}
		if mem := inspect(t, wsOther.Name, "{{.HostConfig.Memory}}"); mem != "1610612736" {
			return fmt.Errorf("hubot Memory = %s, want 1536MiB", mem)
		}
		if nano := inspect(t, wsA.Name, "{{.HostConfig.NanoCpus}}"); nano != "1000000000" {
			return fmt.Errorf("A NanoCpus changed to %s", nano)
		}
		// No cross-contamination between users.
		if got := strings.TrimSpace(execIn(t, wsOther.Name, "printenv", "E2E_API_TOKEN")); got != "" {
			return fmt.Errorf("owner's secret leaked into hubot's workspace")
		}
		if got := strings.TrimSpace(execIn(t, wsA.Name, "printenv", "HUBOT_API_TOKEN")); got != "" {
			return fmt.Errorf("hubot's secret leaked into owner's workspace")
		}
		return nil
	})

	// PB-5: secrets are configured while these prebuilds build; they must be
	// injected at runtime only, never baked into the image.
	check("PB-5 secrets are injected at runtime and never in a prebuild image", func() error {
		for _, tag := range []string{imgA, imgAlt, imgOther} {
			dump, leaked := imageMentions(t, tag, ownerSecret)
			if leaked {
				return fmt.Errorf("prebuild image %s mentions the owner secret:\n%s", tag, tail(dump, 10))
			}
			dump, leaked = imageMentions(t, tag, otherSecret)
			if leaked {
				return fmt.Errorf("prebuild image %s mentions hubot's secret:\n%s", tag, tail(dump, 10))
			}
		}
		for _, c := range []struct{ name, key, want string }{
			{wsA.Name, "E2E_API_TOKEN", ownerSecret}, // built the image
			{wsB.Name, "E2E_API_TOKEN", ownerSecret}, // prebuild hit
			{wsOther.Name, "HUBOT_API_TOKEN", otherSecret},
		} {
			if got := strings.TrimSpace(execIn(t, c.name, "printenv", c.key)); got != c.want {
				return fmt.Errorf("runtime env %s in %s = %q, want %q", c.key, c.name, got, c.want)
			}
		}
		return nil
	})

	// PB-4: five concurrent creates of the same repo share one key.
	const storm = 5
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		stormWS []wsInfo
		creates []error
	)
	for i := 0; i < storm; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ws, err := h.tryCreate(owner, provID, "acme/storm", "main", "small")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				creates = append(creates, err)
				return
			}
			stormWS = append(stormWS, ws)
		}()
	}
	wg.Wait()
	if len(creates) > 0 {
		t.Fatalf("concurrent creates failed: %v", creates)
	}
	for _, ws := range stormWS {
		h.waitState(owner, ws.ID, "running", 15*time.Minute)
	}
	stormImgs := make([]string, len(stormWS))
	for i, ws := range stormWS {
		stormImgs[i] = e.builtImage(ws.ID)
	}
	imgStorm := stormImgs[0]

	check("PB-4 five concurrent creates run one build on one image", func() error {
		if !strings.HasPrefix(imgStorm, "localhost/"+prefix+"prebuild-") {
			return fmt.Errorf("storm image = %q, want a prebuild tag", imgStorm)
		}
		hits, builds, id := 0, 0, ""
		for i, ws := range stormWS {
			if stormImgs[i] != imgStorm {
				return fmt.Errorf("workspace %d image = %q, want %q", i, stormImgs[i], imgStorm)
			}
			got := inspect(t, ws.Name, "{{.Image}}")
			if id == "" {
				id = got
			} else if got != id {
				return fmt.Errorf("workspace %d runs image id %q, want %q", i, got, id)
			}
			l := e.buildLog(ws.ID)
			hasHit, hasCLI := strings.Contains(l, "using prebuild"), strings.Contains(l, "@devcontainers/cli")
			switch {
			case hasHit && hasCLI:
				return fmt.Errorf("workspace %d log shows both a build and a reuse", i)
			case hasHit:
				hits++
			case hasCLI:
				builds++
			default:
				return fmt.Errorf("workspace %d log shows neither a build nor a prebuild reuse:\n%s", i, tail(l, 12))
			}
		}
		if builds != 1 || hits != storm-1 {
			return fmt.Errorf("%d builds and %d prebuild hits, want 1 and %d", builds, hits, storm-1)
		}
		return nil
	})

	// PB-6: GC collects the prebuild tag of the deleted alt workspace and an
	// orphan ws-* tag, keeps every in-use prebuild tag and the base image.
	keepStorm := stormWS[0]
	for _, ws := range stormWS[1:] {
		if code := h.do(owner, "DELETE", fmt.Sprintf("/api/workspaces/%d", ws.ID)); code != http.StatusNoContent {
			t.Fatalf("delete storm %s = %d", ws.Name, code)
		}
	}
	if code := h.do(owner, "DELETE", fmt.Sprintf("/api/workspaces/%d", wsAlt.ID)); code != http.StatusNoContent {
		t.Fatalf("delete alt %s = %d", wsAlt.Name, code)
	}
	orphan := "localhost/" + prefix + "ws-999999:latest"
	if out, err := exec.Command("podman", "tag", "docker.io/library/debian:bookworm-slim", orphan).CombinedOutput(); err != nil {
		t.Fatalf("tag orphan image: %v %s", err, out)
	}

	check("PB-6 image GC removes stale and orphan tags and keeps in-use ones", func() error {
		if err := h.eventually(time.Minute, func() error {
			if _, err := exec.Command("podman", "container", "exists", prefix+wsAlt.Name).CombinedOutput(); err == nil {
				return fmt.Errorf("deleted alt container %s still exists", wsAlt.Name)
			}
			return nil
		}); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		eng, err := engine.New(engine.Options{Host: e.dockerHost})
		if err != nil {
			return err
		}
		defer eng.Close()
		pool, err := pgxpool.New(ctx, e.dsn)
		if err != nil {
			return err
		}
		defer pool.Close()
		res, err := imagegc.Run(ctx, gcEngine{eng}, store.New(pool, nil), imagegc.Options{
			Prefix: prefix,
			// The test cannot wait 24h: let GC treat every image as old.
			Now: func() time.Time { return time.Now().Add(48 * time.Hour) },
		})
		if err != nil {
			return err
		}
		removed := map[string]bool{}
		for _, tag := range res.Removed {
			removed[tag] = true
		}
		if !removed[imgAlt] {
			return fmt.Errorf("stale prebuild %s not removed (removed %v)", imgAlt, res.Removed)
		}
		if !removed[orphan] {
			return fmt.Errorf("orphan ws tag %s not removed (removed %v)", orphan, res.Removed)
		}
		for _, tag := range []string{imgA, imgOther, imgStorm} {
			if removed[tag] {
				return fmt.Errorf("in-use prebuild %s was removed", tag)
			}
			if out, err := exec.Command("podman", "image", "exists", tag).CombinedOutput(); err != nil {
				return fmt.Errorf("in-use prebuild %s gone: %s", tag, out)
			}
		}
		for _, tag := range []string{imgAlt, orphan} {
			if _, err := exec.Command("podman", "image", "exists", tag).CombinedOutput(); err == nil {
				return fmt.Errorf("collected tag %s still exists", tag)
			}
		}
		if out, err := exec.Command("podman", "image", "exists", "docker.io/library/debian:bookworm-slim").CombinedOutput(); err != nil {
			return fmt.Errorf("base image removed by GC: %s", out)
		}
		// The surviving storm workspace still runs on the kept prebuild.
		if got := inspect(t, keepStorm.Name, "{{.Image}}"); got == "" {
			return fmt.Errorf("kept storm container lost its image")
		}
		return nil
	})

	b, _ := json.MarshalIndent(report, "", "  ")
	t.Logf("prebuild report:\n%s", b)
}

// ---- prebuild helpers ----

// repoBranch is one branch's tree for makeRepoBranches.
type repoBranch struct {
	name  string
	files map[string]string
}

// makeRepoBranches creates a bare repo with one fixture commit per branch.
func makeRepoBranches(t *testing.T, root, fullName string, branches ...repoBranch) {
	t.Helper()
	bare := filepath.Join(root, fullName+".git")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, root, "git", "init", "-q", "--bare", bare)
	for _, b := range branches {
		src := filepath.Join(t.TempDir(), "src")
		for name, content := range b.files {
			p := filepath.Join(src, name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte(content), 0o644)
		}
		run(t, src, "git", "init", "-q", "-b", b.name)
		run(t, src, "git", "add", ".")
		tree := output(t, src, nil, "git", "write-tree")
		sha := output(t, src, []string{"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.test",
			"GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.test"}, "git", "commit-tree", tree, "-m", "fixture")
		// Push the fixture commit into the bare repo on its branch.
		run(t, src, "git", "push", "-q", bare, sha+":refs/heads/"+b.name)
	}
	run(t, bare, "git", "symbolic-ref", "HEAD", "refs/heads/"+branches[0].name)
}

// mustCreate creates a workspace from the test goroutine and fails on error.
func mustCreate(t *testing.T, h *harness, s *session, providerID int64, repo, branch, size string) wsInfo {
	t.Helper()
	ws, err := h.tryCreate(s, providerID, repo, branch, size)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

// tryCreate posts a workspace create without failing, so concurrent checks
// can collect every response themselves.
func (h *harness) tryCreate(s *session, providerID int64, repo, branch, size string) (wsInfo, error) {
	body, _ := json.Marshal(map[string]any{"provider_id": providerID, "repo": repo, "branch": branch, "size": size})
	req, _ := http.NewRequest("POST", dash+"/api/workspaces", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", s.csrf)
	resp, err := s.c.Do(req)
	if err != nil {
		return wsInfo{}, fmt.Errorf("create %s@%s: %w", repo, branch, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var ws wsInfo
	if resp.StatusCode/100 != 2 || json.Unmarshal(raw, &ws) != nil || ws.ID == 0 {
		return wsInfo{}, fmt.Errorf("create %s@%s = %d %s", repo, branch, resp.StatusCode, raw)
	}
	return ws, nil
}

// form posts a dashboard form with the session's CSRF field.
func (h *harness) form(s *session, path string, vals url.Values) (int, string) {
	vals.Set("csrf_token", s.csrf)
	req, _ := http.NewRequest("POST", dash+path, strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.c.Do(req)
	if err != nil {
		h.fatal("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// state returns the workspace's current state from the API.
func (h *harness) state(s *session, id int64) string {
	var ws wsInfo
	h.getJSON(s, fmt.Sprintf("/api/workspaces/%d", id), &ws)
	return ws.State
}

// stepSeconds returns the seconds between two step markers in a build log,
// or -1 when either marker is missing.
func stepSeconds(log, from, to string) int {
	at := func(step string) (time.Time, bool) {
		for _, line := range strings.Split(log, "\n") {
			ts, rest, ok := strings.Cut(line, " ==> ")
			if !ok || rest != step {
				continue
			}
			t, err := time.Parse(time.RFC3339, ts)
			if err == nil {
				return t, true
			}
		}
		return time.Time{}, false
	}
	a, okA := at(from)
	b, okB := at(to)
	if !okA || !okB {
		return -1
	}
	return int(b.Sub(a).Seconds())
}

// imageMentions reports whether the image config or history contains needle.
func imageMentions(t *testing.T, tag, needle string) (string, bool) {
	t.Helper()
	inspect, _ := exec.Command("podman", "image", "inspect", tag).Output()
	history, _ := exec.Command("podman", "history", "--no-trunc", tag).Output()
	all := string(inspect) + string(history)
	return all, strings.Contains(all, needle)
}

// gcEngine adapts *engine.Engine to imagegc.Engine.
type gcEngine struct{ eng *engine.Engine }

func (a gcEngine) ListImages(ctx context.Context) ([]imagegc.Image, error) {
	infos, err := a.eng.Images(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]imagegc.Image, len(infos))
	for i, in := range infos {
		out[i] = imagegc.Image{ID: in.ID, Tags: in.Tags, Created: in.Created}
	}
	return out, nil
}

func (a gcEngine) RemoveImage(ctx context.Context, ref string) error {
	return a.eng.RemoveImage(ctx, ref)
}
