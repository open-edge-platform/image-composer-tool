package overlay

import (
	"strings"
	"testing"
)

// The builds under test do not run as root; the check for it has its own test.
func init() { geteuidFn = func() int { return 0 } }

func TestISOBuilderRefusesToRunAsAPlainUser(t *testing.T) {
	r := newISOBuilderRig(t)
	orig := geteuidFn
	geteuidFn = func() int { return 1000 }
	t.Cleanup(func() { geteuidFn = orig })
	err := r.b.Preprocess()
	if err == nil || !strings.Contains(err.Error(), "must run as root") {
		t.Fatalf("err = %v, want the root requirement", err)
	}
	if len(r.mounts.mounts) != 0 {
		t.Errorf("mounted before the check: %v", r.mounts.mounts)
	}
}
