package toolset

import (
	"context"
	"testing"

	"github.com/cplieger/toolbelt/v3"
)

// stopEngine returns a function that shuts eng down and fails t if the engine
// does not stop cleanly.
func stopEngine(t *testing.T, eng *toolbelt.Engine) func() {
	t.Helper()
	return func() {
		if err := eng.Shutdown(context.Background()); err != nil {
			t.Errorf("toolbelt Engine.Shutdown: %v", err)
		}
	}
}
