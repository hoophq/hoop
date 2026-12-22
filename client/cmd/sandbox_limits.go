package cmd

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"

	openshellv1 "github.com/ai-openshell/sdk-go/proto/openshellv1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// OpenShell 0.1.11 has no default limit for a Docker sandbox and takes one
// from the create request only. The front door sets it there, so it does not
// depend on the version or the good will of the developer's client.

const (
	sandboxCreateSandboxPath = sandboxGatewayAPIPrefix + "CreateSandbox"
	// The default size limit of a gRPC message, and its frame header.
	sandboxCreateRequestMax = 4<<20 + 5

	sandboxLimitOff        = "off"
	sandboxMinCPUs         = 0.5
	sandboxMinMemoryMiB    = 1 << 10
	sandboxDefaultMinGiB   = 4 // building and testing the hoop client takes 3.4 GiB
	sandboxMemoryFlagUsage = "Memory of each new sandbox, like 8Gi, or off"
	sandboxCPUsFlagUsage   = "CPUs of each new sandbox, like 4, or off"
)

// sandboxLimits is what one sandbox may use. Zero is no limit.
type sandboxLimits struct {
	CPUs      float64 `json:"cpus"`
	MemoryMiB int64   `json:"memory_mib"`
}

// parseSandboxLimits reads the settings of the host. An empty one is zero, and
// the default applies.
func parseSandboxLimits(cfg sandboxHostConfig) (sandboxLimits, error) {
	var l sandboxLimits
	if raw := cfg.SandboxCPUs; raw != "" && raw != sandboxLimitOff {
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(n >= sandboxMinCPUs) || math.IsInf(n, 0) {
			return l, fmt.Errorf("invalid --sandbox-cpus %q: give a number from %v, for example 4, or %s", raw, sandboxMinCPUs, sandboxLimitOff)
		}
		l.CPUs = n
	}
	if raw := cfg.SandboxMemory; raw != "" && raw != sandboxLimitOff {
		number, unit := raw, int64(0)
		if n, ok := strings.CutSuffix(raw, "Gi"); ok {
			number, unit = n, 1<<10
		} else if n, ok := strings.CutSuffix(raw, "Mi"); ok {
			number, unit = n, 1
		}
		n, err := strconv.ParseInt(number, 10, 32)
		if err != nil || n*unit < sandboxMinMemoryMiB {
			return l, fmt.Errorf("invalid --sandbox-memory %q: give a size from 1Gi, for example 8Gi, or %s", raw, sandboxLimitOff)
		}
		l.MemoryMiB = n * unit
	}
	return l, nil
}

// resolveSandboxLimits applies the defaults and the size of the host. A saved
// value that a smaller VM no longer has becomes all that the VM has: Docker
// refuses more CPUs, and no sandbox would start.
func resolveSandboxLimits(cfg sandboxHostConfig, host sandboxLimits) (sandboxLimits, error) {
	l, err := parseSandboxLimits(cfg)
	if err != nil {
		return l, err
	}
	if cfg.SandboxCPUs == "" {
		l.CPUs = host.CPUs / 2
	}
	if cfg.SandboxMemory == "" {
		gib := max((host.MemoryMiB/4+512)>>10, sandboxDefaultMinGiB)
		l.MemoryMiB = min(gib<<10, host.MemoryMiB/2)
	}
	return sandboxLimits{min(l.CPUs, host.CPUs), min(l.MemoryMiB, host.MemoryMiB)}, nil
}

// checkSandboxLimitFlags refuses a new value over the size of the host.
func checkSandboxLimitFlags(cfg sandboxHostConfig, host sandboxLimits, cpus, memory bool) error {
	l, err := parseSandboxLimits(cfg)
	switch {
	case err != nil:
		return err
	case cpus && l.CPUs > host.CPUs:
		return fmt.Errorf("invalid --sandbox-cpus %q: this host has %v", cfg.SandboxCPUs, host.CPUs)
	case memory && l.MemoryMiB > host.MemoryMiB:
		return fmt.Errorf("invalid --sandbox-memory %q: this host has %dMi", cfg.SandboxMemory, host.MemoryMiB)
	}
	return nil
}

func (l sandboxLimits) String() string {
	cpus, memory := "no CPU limit", "no memory limit"
	if l.CPUs > 0 {
		cpus = strconv.FormatFloat(l.CPUs, 'f', -1, 64) + " CPUs"
		if l.CPUs == 1 {
			cpus = "1 CPU"
		}
	}
	if l.MemoryMiB > 0 {
		memory = strconv.FormatFloat(float64(l.MemoryMiB*10/1024)/10, 'f', -1, 64) + " GiB of memory"
	}
	return cpus + ", " + memory
}

// loadSandboxLimits returns the limits for a sandbox made now.
func loadSandboxLimits() (sandboxLimits, error) {
	cfg, err := loadSandboxHostConfig()
	if err != nil {
		return sandboxLimits{}, err
	}
	return sandboxHostLimits(cfg)
}

func sandboxHostLimits(cfg sandboxHostConfig) (sandboxLimits, error) {
	host, err := sandboxHostSize()
	if err != nil {
		return sandboxLimits{}, err
	}
	return resolveSandboxLimits(cfg, host)
}

func sandboxHostSize() (sandboxLimits, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return sandboxLimits{}, fmt.Errorf("read the memory size of this host: %w", err)
	}
	defer f.Close()
	mib, err := parseSandboxMemTotal(f)
	return sandboxLimits{float64(runtime.NumCPU()), mib}, err
}

func parseSandboxMemTotal(meminfo io.Reader) (int64, error) {
	s := bufio.NewScanner(meminfo)
	for s.Scan() {
		if v := strings.Fields(s.Text()); len(v) == 3 && v[0] == "MemTotal:" && v[2] == "kB" {
			if kib, err := strconv.ParseInt(v[1], 10, 64); err == nil && kib > 0 {
				return kib >> 10, nil
			}
		}
	}
	return 0, errors.New("the memory size of this host is not in /proc/meminfo")
}

// limitSandboxCreateRequest sets the limits in the one gRPC message of a
// create call, over the ones that the developer asked for. OpenShell 0.1.11
// takes no compressed message, so this takes none either.
func limitSandboxCreateRequest(body []byte, l sandboxLimits) ([]byte, error) {
	if len(body) < 5 || body[0] != 0 || uint64(binary.BigEndian.Uint32(body[1:5])) != uint64(len(body)-5) {
		return nil, errors.New("the create request is not one uncompressed gRPC message")
	}
	req := &openshellv1.CreateSandboxRequest{}
	if err := proto.Unmarshal(body[5:], req); err != nil {
		return nil, errors.New("the create request is not valid")
	}
	if req.Spec == nil {
		req.Spec = &openshellv1.SandboxSpec{}
	}
	if req.Spec.Template == nil {
		req.Spec.Template = &openshellv1.SandboxTemplate{}
	}
	if req.Spec.Template.Resources == nil {
		req.Spec.Template.Resources = &structpb.Struct{}
	}
	res := req.Spec.Template.Resources
	limits := res.Fields["limits"].GetStructValue()
	if limits == nil {
		limits = &structpb.Struct{}
	}
	if limits.Fields == nil {
		limits.Fields = map[string]*structpb.Value{}
	}
	if l.CPUs > 0 {
		limits.Fields["cpu"] = structpb.NewStringValue(strconv.FormatFloat(l.CPUs, 'f', -1, 64))
	}
	if l.MemoryMiB > 0 {
		limits.Fields["memory"] = structpb.NewStringValue(fmt.Sprintf("%dMi", l.MemoryMiB))
	}
	if res.Fields == nil {
		res.Fields = map[string]*structpb.Value{}
	}
	res.Fields["limits"] = structpb.NewStructValue(limits)
	raw, err := proto.Marshal(req)
	if err != nil {
		return nil, err
	}
	return append(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(raw))), raw...), nil
}

// limitSandboxCreate puts the limits of the host in a create call.
func (f *sandboxFrontDoor) limitSandboxCreate(w http.ResponseWriter, r *http.Request) error {
	l, err := f.limits()
	if err != nil {
		return fmt.Errorf("read the sandbox limits of the host: %w", err)
	}
	if l == (sandboxLimits{}) {
		return nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, sandboxCreateRequestMax))
	if err != nil {
		return errors.New("the create request is too large or was cut short")
	}
	if body, err = limitSandboxCreateRequest(body, l); err != nil {
		return err
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	return nil
}
