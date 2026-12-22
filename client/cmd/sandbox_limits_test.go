package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	openshellv1 "github.com/ai-openshell/sdk-go/proto/openshellv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestResolveSandboxLimits(t *testing.T) {
	const gib = 1024
	for _, tt := range []struct {
		cpus, memory string
		hostCPUs     int
		hostMiB      int64
		want         sandboxLimits
		text         string
	}{
		{"", "", 8, 32 * gib, sandboxLimits{4, 8 * gib}, "4 CPUs, 8 GiB of memory"},
		{"", "", 8, 32051, sandboxLimits{4, 8 * gib}, "4 CPUs, 8 GiB of memory"}, // what Linux reports for 32 GB
		{"", "", 16, 64 * gib, sandboxLimits{8, 16 * gib}, "8 CPUs, 16 GiB of memory"},
		{"", "", 4, 16 * gib, sandboxLimits{2, 4 * gib}, "2 CPUs, 4 GiB of memory"},
		{"", "", 2, 7922, sandboxLimits{1, 3961}, "1 CPU, 3.8 GiB of memory"},
		{"", "", 1, 2 * gib, sandboxLimits{1, gib}, "1 CPU, 1 GiB of memory"},
		{"2.5", "6Gi", 8, 32 * gib, sandboxLimits{2.5, 6 * gib}, "2.5 CPUs, 6 GiB of memory"},
		{"8", "1536Mi", 8, 32 * gib, sandboxLimits{8, 1536}, "8 CPUs, 1.5 GiB of memory"},
		{"off", "off", 8, 32 * gib, sandboxLimits{}, "no CPU limit, no memory limit"},
	} {
		got, err := resolveSandboxLimits(sandboxHostConfig{SandboxCPUs: tt.cpus, SandboxMemory: tt.memory}, tt.hostCPUs, tt.hostMiB)
		if err != nil || got != tt.want || got.String() != tt.text {
			t.Errorf("%q %q on %d CPUs, %d MiB = %+v (%s), %v", tt.cpus, tt.memory, tt.hostCPUs, tt.hostMiB, got, got, err)
		}
	}
	for _, cpus := range []string{"0", "-1", "0.4", "9", "NaN", "Inf", "4c", "none"} {
		if _, err := resolveSandboxLimits(sandboxHostConfig{SandboxCPUs: cpus}, 8, 32*gib); err == nil || !strings.Contains(err.Error(), "--sandbox-cpus") {
			t.Errorf("CPUs %q: %v", cpus, err)
		}
	}
	for _, memory := range []string{"0Gi", "-1Gi", "8", "8G", "8GB", "33Gi", "1023Mi", "1.5Gi", "Gi", "9999999999999Gi"} {
		if _, err := resolveSandboxLimits(sandboxHostConfig{SandboxMemory: memory}, 8, 32*gib); err == nil || !strings.Contains(err.Error(), "--sandbox-memory") {
			t.Errorf("memory %q: %v", memory, err)
		}
	}
}

func TestParseSandboxMemTotal(t *testing.T) {
	if got, err := parseSandboxMemTotal(strings.NewReader("MemFree: 1 kB\nMemTotal:       32843448 kB\n")); got != 32073 || err != nil {
		t.Errorf("got %d, %v", got, err)
	}
	for _, bad := range []string{"", "MemTotal: x kB\n", "MemTotal: 5\n", "MemTotal: 0 kB\n", "MemTotal: 5 MB\n"} {
		if _, err := parseSandboxMemTotal(strings.NewReader(bad)); err == nil {
			t.Errorf("%q gave no error", bad)
		}
	}
}

func TestSandboxFrontDoorLimitsNewSandboxes(t *testing.T) {
	fx := newFrontDoorFixture(t)
	bob := openshellv1.NewOpenShellClient(fx.dial("bob", 11))
	request := func() *openshellv1.CreateSandboxRequest {
		r := &openshellv1.CreateSandboxRequest{
			WorkspaceScope: sandboxTestScope("dev-bob"), Name: "s", Labels: map[string]string{"a": "b"},
			Spec: &openshellv1.SandboxSpec{Command: []string{"x"}, Template: &openshellv1.SandboxTemplate{Image: "img"}},
		}
		// A field this build does not know must survive.
		r.Spec.ProtoReflect().SetUnknown(protowire.AppendVarint(protowire.AppendTag(nil, 999, protowire.VarintType), 1))
		return r
	}
	create := func(r *openshellv1.CreateSandboxRequest) *openshellv1.CreateSandboxRequest {
		t.Helper()
		if _, err := bob.CreateSandbox(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		if got := fx.gateway.take(); got != "CreateSandbox as bob" {
			t.Fatalf("calls = %s", got)
		}
		return fx.gateway.created
	}
	resources := func(limits map[string]any) *structpb.Struct {
		s, err := structpb.NewStruct(map[string]any{"limits": limits})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	if got := create(request()); !proto.Equal(got, request()) {
		t.Errorf("without a limit, the request changed: %v", got)
	}

	fx.limits = sandboxLimits{CPUs: 2.5, MemoryMiB: 8192}
	want := request()
	want.Spec.Template.Resources = resources(map[string]any{"cpu": "2.5", "memory": "8192Mi"})
	if got := create(request()); !proto.Equal(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	more := request()
	more.Spec.Template.Resources = resources(map[string]any{"cpu": "64", "memory": "512Gi"})
	if got := create(more); !proto.Equal(got, want) {
		t.Errorf("the developer raised the limit: %v", got)
	}
	if got := create(&openshellv1.CreateSandboxRequest{}); !proto.Equal(got.GetSpec().GetTemplate().GetResources(), want.Spec.Template.Resources) {
		t.Errorf("a request without a template got no limit: %v", got)
	}

	fx.limits = sandboxLimits{MemoryMiB: 1024}
	if got := create(request()); !proto.Equal(got.Spec.Template.Resources, resources(map[string]any{"memory": "1024Mi"})) {
		t.Errorf("memory only: %v", got)
	}

	fx.limitsErr = errors.New("bad config")
	if _, err := bob.CreateSandbox(context.Background(), request()); status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "bad config") {
		t.Errorf("unreadable limits: %v", err)
	}
	if got := fx.gateway.take(); got != "" {
		t.Errorf("a refused call reached the gateway: %s", got)
	}
}

func TestLimitSandboxCreateRequestRefusesBadFrames(t *testing.T) {
	raw, _ := proto.Marshal(&openshellv1.CreateSandboxRequest{Name: "s"})
	frame := sandboxTestFrame(raw)
	compressed := append([]byte{1}, frame[1:]...)
	for name, body := range map[string][]byte{
		"empty": nil, "short": frame[:4], "cut": frame[:len(frame)-1], "two messages": append(frame[:len(frame):len(frame)], frame...),
		"compressed": compressed, "bytes after the message": append(frame[:len(frame):len(frame)], 0x12, 1, 'x'), "not protobuf": sandboxTestFrame([]byte{0xff}),
	} {
		if _, err := limitSandboxCreateRequest(body, sandboxLimits{CPUs: 1}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
