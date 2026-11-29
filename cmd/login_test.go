package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// loginOutput runs performLogin against a fake device-flow server and returns what it printed.
func loginOutput(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/auth/device/code":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"device_code": "dc", "user_code": "ABCD-EFGH", "expires_in": 60, "interval": 1,
				"verification_uri": "https://app.example.test/device?code=ABCD-EFGH",
			})
		case "/v1/auth/device/token":
			_ = json.NewEncoder(w).Encode(map[string]string{"api_key": "sk_test_login", "token_type": "api_key"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	var out bytes.Buffer
	c := &cobra.Command{}
	c.SetOut(&out)
	c.SetErr(&out)
	if _, err := performLogin(c, srv.URL, false); err != nil {
		t.Fatalf("performLogin: %v", err)
	}
	return out.String()
}

func TestLoginURLCarriesInstallCampaign(t *testing.T) {
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("PC_CAMPAIGN", "")
	dir := filepath.Join(cfgHome, "promptconduit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "campaign"), []byte("havoptic/house-promptconduit-test-feed\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out := loginOutput(t)
	want := "https://app.example.test/device?code=ABCD-EFGH&utm_campaign=house-promptconduit-test-feed&utm_source=havoptic"
	if !strings.Contains(out, want) {
		t.Fatalf("login output missing campaign URL %q:\n%s", want, out)
	}
}

func TestLoginURLUnchangedWithoutCampaign(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PC_CAMPAIGN", "")

	out := loginOutput(t)
	if strings.Contains(out, "utm_") || !strings.Contains(out, "https://app.example.test/device?code=ABCD-EFGH\n") {
		t.Fatalf("login URL must be unchanged without a campaign:\n%s", out)
	}
}
