// Package imagegc removes workspace images the engine no longer needs:
// per-workspace ws-<id> tags whose workspace is gone, and content-addressed
// prebuild tags no live workspace references. Anything younger than MinAge is
// left alone so an in-flight first build is never collected.
package imagegc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"webforge/internal/core"
)

// Image is one engine image as GC sees it.
type Image struct {
	ID      string
	Tags    []string
	Created time.Time
}

// Engine is the image-lifecycle slice of the container runtime.
type Engine interface {
	ListImages(ctx context.Context) ([]Image, error)
	RemoveImage(ctx context.Context, ref string) error
}

// Store is the persistence slice GC needs: every workspace and its stored
// resolved config (built_image lives inside resolved_json).
type Store interface {
	Workspaces(ctx context.Context, ownerID int64) ([]core.Workspace, error)
	Config(ctx context.Context, workspaceID int64) (resolvedJSON, sourcesJSON []byte, devcontainerPath string, err error)
}

// Options tunes a collection pass.
type Options struct {
	// Prefix is the engine object prefix (e.g. "webforge-"); candidates are
	// tags under localhost/<prefix>prebuild-* and localhost/<prefix>ws-*.
	Prefix string
	// MinAge protects freshly built images; default 24h.
	MinAge time.Duration
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Result reports what one pass did.
type Result struct {
	Scanned int      `json:"scanned"`
	Removed []string `json:"removed"`
	Kept    int      `json:"kept"`
}

// candidate reports whether a repo tag belongs to WebForge-managed images.
func candidate(tag, prefix string) bool {
	return strings.HasPrefix(tag, "localhost/"+prefix+"prebuild-") ||
		strings.HasPrefix(tag, "localhost/"+prefix+"ws-")
}

// Run collects unreferenced workspace images. It never removes base images,
// runtime dirs, or anything outside the managed tag prefixes.
func Run(ctx context.Context, eng Engine, st Store, o Options) (Result, error) {
	if o.Prefix == "" {
		o.Prefix = "webforge-"
	}
	if o.MinAge <= 0 {
		o.MinAge = 24 * time.Hour
	}
	if o.Now == nil {
		o.Now = time.Now
	}

	keep, err := inUse(ctx, st)
	if err != nil {
		return Result{}, err
	}
	images, err := eng.ListImages(ctx)
	if err != nil {
		return Result{}, err
	}

	var res Result
	for _, img := range images {
		res.Scanned++
		if o.Now().Sub(img.Created) < o.MinAge {
			continue
		}
		for _, tag := range img.Tags {
			if !candidate(tag, o.Prefix) || keep[tag] {
				continue
			}
			if err := eng.RemoveImage(ctx, tag); err != nil {
				return res, fmt.Errorf("remove %s: %w", tag, err)
			}
			res.Removed = append(res.Removed, tag)
		}
		// Count images that survived untouched for the report.
		stillThere := false
		for _, tag := range img.Tags {
			if candidate(tag, o.Prefix) && keep[tag] {
				stillThere = true
			}
		}
		if stillThere {
			res.Kept++
		}
	}
	return res, nil
}

// inUse collects the built_image of every workspace that is not deleted.
func inUse(ctx context.Context, st Store) (map[string]bool, error) {
	wss, err := st.Workspaces(ctx, 0)
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}
	keep := map[string]bool{}
	for _, ws := range wss {
		if ws.State == core.StateDeleted {
			continue
		}
		resolved, _, _, err := st.Config(ctx, ws.ID)
		if err != nil {
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			return nil, fmt.Errorf("config for workspace %d: %w", ws.ID, err)
		}
		var cfg struct {
			BuiltImage string `json:"built_image"`
		}
		if json.Unmarshal(resolved, &cfg) == nil && cfg.BuiltImage != "" {
			keep[cfg.BuiltImage] = true
		}
	}
	return keep, nil
}
