package cmd

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/fake"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
)

func TestApplySandboxHostInitFlagsIAP(t *testing.T) {
	saved := sandboxHostConfig{Image: "img", Addresses: []string{"vm.internal"}, IAP: &sandboxIAPTarget{Instance: "old", Zone: "z", Project: "p"}}
	for name, tc := range map[string]struct {
		saved   sandboxHostConfig
		args    []string
		want    *sandboxIAPTarget
		wantErr string
	}{
		"no flag keeps the saved target": {saved: saved, want: saved.IAP},
		"all three replace it": {
			saved: saved, args: []string{"--iap-instance=new", "--iap-zone=a", "--iap-project=b"},
			want: &sandboxIAPTarget{Instance: "new", Zone: "a", Project: "b"},
		},
		"all empty turn IAP off": {saved: saved, args: []string{"--iap-instance=", "--iap-zone=", "--iap-project="}},
		"one alone is refused":   {saved: saved, args: []string{"--iap-instance=new"}, wantErr: "together"},
		"one empty is refused":   {saved: saved, args: []string{"--iap-instance=new", "--iap-zone= ", "--iap-project=b"}, wantErr: "together"},
		"neither IAP nor address": {
			saved: sandboxHostConfig{Image: "img", IAP: saved.IAP},
			args:  []string{"--iap-instance=", "--iap-zone=", "--iap-project="}, wantErr: "--address",
		},
	} {
		t.Run(name, func(t *testing.T) {
			old := sandboxHostFlags
			t.Cleanup(func() { sandboxHostFlags = old })
			cmd, _, err := newSandboxHostCmd().Find([]string{"init"})
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			got, err := applySandboxHostInitFlags(cmd, tc.saved)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (got.IAP == nil) != (tc.want == nil) || (got.IAP != nil && *got.IAP != *tc.want) {
				t.Fatalf("IAP = %+v, want %+v", got.IAP, tc.want)
			}
		})
	}
}

func TestParseSandboxDeveloper(t *testing.T) {
	for raw, want := range map[string]string{
		"alice": "alice", " Alice ": "alice", "a-1": "a-1", strings.Repeat("a", 31): strings.Repeat("a", 31),
	} {
		if got, err := parseSandboxDeveloper(raw); err != nil || got != want {
			t.Errorf("%q: got %q, %v", raw, got, err)
		}
	}
	// ":" would let a developer name reach the credentials identity.
	for _, raw := range []string{"", "-alice", "alice:credentials", "a/b", "a b", "a.b", strings.Repeat("a", 32)} {
		if got, err := parseSandboxDeveloper(raw); err == nil {
			t.Errorf("%q: accepted as %q", raw, got)
		}
	}
}

func TestSandboxHostAdminAuthRenewsItsToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	if _, err := newSandboxHostAdminAuth(time.Minute); err == nil {
		t.Fatal("no error without the host key")
	}
	paths, err := resolveSandboxStackPaths(hostSandboxStack(sandboxHostConfig{}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(paths.PKIDir, home) {
		t.Fatalf("the test would write to %s", paths.PKIDir)
	}
	if _, err := ensureSandboxHostOIDCKey(paths); err != nil {
		t.Fatal(err)
	}
	// Two headers from one provider: a long-lived token is reused, one that
	// is about to expire is not.
	for ttl, wantSame := range map[time.Duration]bool{time.Hour: true, time.Second: false} {
		auth, err := newSandboxHostAdminAuth(ttl)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for i := range 2 {
			if i > 0 {
				time.Sleep(1100 * time.Millisecond) // claims have a resolution of one second
			}
			md, err := auth.GetRequestMetadata(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, md["authorization"])
		}
		if (got[0] == got[1]) != wantSame {
			t.Errorf("ttl %s: same token = %v, want %v", ttl, got[0] == got[1], wantSame)
		}
	}
}

// strictWorkspaceClient adds what the SDK fake leaves out: provider profiles,
// and the refusal to delete a workspace that still holds one.
type strictWorkspaceClient struct {
	*fake.Client
	profiles   *fakeProfiles
	workspaces strictWorkspaces
	providers  profiledProviders
}

type fakeProfiles struct {
	openshell.ProfileInterface
	items   []*types.ProviderProfile
	failIDs []string
}

func (p *fakeProfiles) ListAll(context.Context, string, ...openshell.ListOptions) ([]*types.ProviderProfile, error) {
	return slices.Clone(p.items), nil
}

func (p *fakeProfiles) Delete(_ context.Context, _, id string, _ ...openshell.DeleteOptions) (*types.DeletionResult, error) {
	if slices.Contains(p.failIDs, id) {
		return nil, errors.New("refused")
	}
	p.items = slices.DeleteFunc(p.items, func(i *types.ProviderProfile) bool { return i.ID == id })
	return &types.DeletionResult{}, nil
}

type profiledProviders struct {
	openshell.ProviderInterface
	profiles *fakeProfiles
}

func (p profiledProviders) Profiles() openshell.ProfileInterface { return p.profiles }

type strictWorkspaces struct {
	openshell.WorkspaceInterface
	profiles *fakeProfiles
}

func (w strictWorkspaces) Delete(ctx context.Context, name string, opts ...openshell.DeleteOptions) (*types.DeletionResult, error) {
	for _, p := range w.profiles.items {
		if p.Scope == "workspace" {
			return nil, errors.New("workspace still contains resources: provider profile")
		}
	}
	return w.WorkspaceInterface.Delete(ctx, name, opts...)
}

func (c *strictWorkspaceClient) Workspaces() openshell.WorkspaceInterface { return c.workspaces }
func (c *strictWorkspaceClient) Providers() openshell.ProviderInterface   { return c.providers }

func newStrictWorkspaceClient(t *testing.T, user string) *strictWorkspaceClient {
	t.Helper()
	ws := sandboxDeveloperWorkspace(user)
	base := fake.NewClient()
	t.Cleanup(func() { _ = base.Close() })
	if _, err := base.Workspaces().Create(t.Context(), ws, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := base.Providers().Create(t.Context(), ws, &types.Provider{Name: "claude", Type: "claude"}); err != nil {
		t.Fatal(err)
	}
	profiles := &fakeProfiles{items: []*types.ProviderProfile{
		{ID: "built-in", Scope: "platform"}, {ID: "own", Scope: "workspace"},
	}}
	return &strictWorkspaceClient{
		Client: base, profiles: profiles,
		workspaces: strictWorkspaces{base.Workspaces(), profiles},
		providers:  profiledProviders{base.Providers(), profiles},
	}
}

func TestDeleteSandboxDeveloperWorkspace(t *testing.T) {
	client := newStrictWorkspaceClient(t, "alice")
	if err := deleteSandboxDeveloperWorkspace(t.Context(), io.Discard, client, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Workspaces().Get(t.Context(), "dev-alice"); !openshell.IsNotFound(err) {
		t.Fatalf("the workspace is still there: %v", err)
	}
	if len(client.profiles.items) != 1 || client.profiles.items[0].ID != "built-in" {
		t.Fatalf("profiles left = %+v, want only the built-in one", client.profiles.items)
	}
	// A second run has nothing to do.
	if err := deleteSandboxDeveloperWorkspace(t.Context(), io.Discard, client, "alice"); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteSandboxDeveloperWorkspaceFinishesOnTheNextRun(t *testing.T) {
	client := newStrictWorkspaceClient(t, "alice")
	client.profiles.failIDs = []string{"own"}
	err := deleteSandboxDeveloperWorkspace(t.Context(), io.Discard, client, "alice")
	if err == nil || !strings.Contains(err.Error(), "Run the same command again") {
		t.Fatalf("error = %v", err)
	}
	if left, _ := client.Client.Providers().ListAll(t.Context(), "dev-alice"); len(left) != 0 {
		t.Fatal("the credential is still there")
	}
	client.profiles.failIDs = nil
	if err := deleteSandboxDeveloperWorkspace(t.Context(), io.Discard, client, "alice"); err != nil {
		t.Fatal(err)
	}
}
