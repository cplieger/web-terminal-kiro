package app

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestKeepPicture_twoInOneSecondAreTwo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	now := time.Date(2026, 8, 15, 10, 42, 11, 0, time.FixedZone("", 2*60*60))
	var wg sync.WaitGroup
	paths := make([]string, 20)
	for i := range paths {
		wg.Go(func() {
			p, err := keepPicture(t.Context(), dir, "image/jpeg", strings.NewReader(strings.Repeat("x", i)), now)
			if err != nil {
				t.Error(err)
			}
			paths[i] = p.Path
		})
	}
	wg.Wait()
	for i, path := range paths {
		if text, err := os.ReadFile(path); err != nil || len(text) != i {
			t.Errorf("picture %d at %s has %d bytes (%v)", i, path, len(text), err)
		}
	}
	slices.Sort(paths)
	if len(slices.Compact(paths)) != 20 || !slices.Contains(paths, filepath.Join(dir, "pasted-2026-08-15T08-42-11.jpg")) || !slices.Contains(paths, filepath.Join(dir, "pasted-2026-08-15T08-42-11-20.jpg")) {
		t.Errorf("the pictures are at %q, want 20 names by the time in UTC", paths)
	}
}

// A picture that stops on its way leaves no file behind.
func TestKeepPicture_halfAPictureIsNone(t *testing.T) {
	dir := t.TempDir()
	broken := io.MultiReader(strings.NewReader("half"), &failing{})
	if p, err := keepPicture(t.Context(), dir, "image/png", broken, time.Now()); err == nil {
		t.Errorf("it is at %s", p.Path)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("%v is left (%v)", left, err)
	}
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errors.New("the connection is gone") }
