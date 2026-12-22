package cmd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	datamodelv1 "github.com/ai-openshell/sdk-go/proto/datamodelv1"
	openshellv1 "github.com/ai-openshell/sdk-go/proto/openshellv1"
	"github.com/hoophq/hoop/common/log"
	"google.golang.org/protobuf/proto"
)

// OpenShell 0.1.11 lets only a workspace Admin write a provider, and an Admin
// may also change policies, provider profiles and members. A developer stays
// a User: the front door sends the two calls that save a sign-in as a second
// identity, Admin of that developer's workspace only, after it checks every
// field of the request.
const (
	sandboxCreateProviderPath = sandboxGatewayAPIPrefix + "CreateProvider"
	sandboxUpdateProviderPath = sandboxGatewayAPIPrefix + "UpdateProvider"

	sandboxCredentialRequestMax = 64 << 10
)

// sandboxCredentialSubject cannot match a developer: names hold no colon.
func sandboxCredentialSubject(user string) string { return user + ":credentials" }

// sandboxDeveloperProviders are the providers a developer may write, by name,
// with the profile the host imported for each.
func sandboxDeveloperProviders() (map[string]types.ProviderProfile, error) {
	out := map[string]types.ProviderProfile{sandboxGitHubProvider: sandboxGitHubProfile()}
	for _, preset := range sandboxAgents["claude"].ProviderPresets {
		p, err := decodeEmbeddedProviderProfile(preset.ProfileYAML)
		if err != nil {
			return nil, err
		}
		out[preset.DefaultProviderName] = p
	}
	return out, nil
}

// checkSandboxCredentialRequest reads the one gRPC message of a credential
// call and returns the provider it names. It refuses another workspace,
// another provider or profile, and any field that a sign-in does not set.
func checkSandboxCredentialRequest(path, workspace string, body []byte, allowed map[string]types.ProviderProfile) (string, error) {
	if len(body) < 5 || body[0] != 0 || uint64(binary.BigEndian.Uint32(body[1:5])) != uint64(len(body)-5) {
		return "", errors.New("the credential request is not one uncompressed gRPC message")
	}
	var got proto.Message
	var scope *datamodelv1.WorkspaceSelector
	var p *datamodelv1.Provider
	switch path {
	case sandboxCreateProviderPath:
		m := &openshellv1.CreateProviderRequest{}
		if err := proto.Unmarshal(body[5:], m); err != nil {
			return "", errors.New("the credential request is not valid")
		}
		got, scope, p = m, m.GetWorkspaceScope(), m.GetProvider()
	case sandboxUpdateProviderPath:
		m := &openshellv1.UpdateProviderRequest{}
		if err := proto.Unmarshal(body[5:], m); err != nil {
			return "", errors.New("the credential request is not valid")
		}
		got, scope, p = m, m.GetWorkspaceScope(), m.GetProvider()
	default:
		return "", fmt.Errorf("%s is not a credential call", path)
	}

	name := p.GetMetadata().GetName()
	for _, ws := range []string{scope.GetWorkspace(), p.GetProfileWorkspace()} {
		if ws != workspace {
			return name, fmt.Errorf("the request names workspace %q; you may write credentials in %s only", ws, workspace)
		}
	}
	profile, ok := allowed[name]
	if !ok || p.GetType() != profile.ID {
		return name, fmt.Errorf("provider %q of type %q is not one the host set up for you", name, p.GetType())
	}
	for key := range p.GetCredentials() {
		if !slices.ContainsFunc(profile.Credentials, func(c types.ProfileCredential) bool { return slices.Contains(c.EnvVars, key) }) {
			return name, fmt.Errorf("the request sets a credential that provider %s does not have", name)
		}
	}

	// Build the only request a sign-in needs. Any other field, also one this
	// build does not know, makes the two differ.
	clean := &datamodelv1.Provider{
		Metadata: &datamodelv1.ObjectMeta{
			Id: p.GetMetadata().GetId(), Name: name, ResourceVersion: p.GetMetadata().GetResourceVersion(),
		},
		Type: profile.ID, Credentials: p.GetCredentials(), ProfileWorkspace: workspace,
	}
	wantScope := &datamodelv1.WorkspaceSelector{Selection: &datamodelv1.WorkspaceSelector_Workspace{Workspace: workspace}}
	var want proto.Message = &openshellv1.CreateProviderRequest{Provider: clean, WorkspaceScope: wantScope}
	if path == sandboxUpdateProviderPath {
		want = &openshellv1.UpdateProviderRequest{Provider: clean, WorkspaceScope: wantScope}
	}
	if !proto.Equal(got, want) {
		return name, fmt.Errorf("the request for provider %s sets a field that a sign-in does not need", name)
	}
	return name, nil
}

func logSandboxCredentialCall(user, method, provider string, refused error) {
	l := log.With("developer", user, "method", method, "provider", fmt.Sprintf("%.64s", provider))
	if refused != nil {
		l.Warnf("credential call refused: %.300s", refused.Error())
		return
	}
	l.Infof("credential call relayed")
}

// readSandboxCredentialRequest checks a credential call of user and puts the
// checked bytes back as the body to forward.
func (f *sandboxFrontDoor) readSandboxCredentialRequest(w http.ResponseWriter, r *http.Request, user string) (string, error) {
	if ct := r.Header.Get("Content-Type"); ct != "application/grpc" && !strings.HasPrefix(ct, "application/grpc+proto") {
		return "", fmt.Errorf("content type %q is not gRPC", ct)
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, sandboxCredentialRequestMax))
	if err != nil {
		return "", errors.New("the credential request is too large or was cut short")
	}
	name, err := checkSandboxCredentialRequest(r.RequestURI, sandboxDeveloperWorkspace(user), body, f.providers)
	if err != nil {
		return name, err
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	return name, nil
}
