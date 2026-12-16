//nolint:testpackage // The probe is internal to doctor.
package doctor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/integrations/google"
)

func TestGoogleTokenOwnerProbe(t *testing.T) {
	t.Setenv("GOBOT_ENCRYPTION_KEY_FILE", filepath.Join(t.TempDir(), "key"))
	root := filepath.Join(t.TempDir(), "secrets")
	missing := checkGoogleToken(root)
	if missing.OK || missing.Critical {
		t.Fatalf("missing: %+v", missing)
	}
	if err := google.SaveToken(context.Background(), root, &google.Token{Token: "synthetic", Expiry: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if result := checkGoogleToken(root); !result.OK {
		t.Fatalf("valid: %+v", result)
	}
	path := filepath.Join(filepath.Dir(root), "workspace", "dpapi_secrets.json")
	if err := os.WriteFile(path, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := checkGoogleToken(root)
	if result.OK || !result.Critical || result.Remediation != "stored Google token unreadable on this machine; run gobot reauth" {
		t.Fatalf("unreadable: %+v", result)
	}
}
