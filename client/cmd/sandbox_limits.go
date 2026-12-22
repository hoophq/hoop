package cmd

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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
	// The default size limit of a gRPC message.
	sandboxCreateRequestMax = 4 << 20

	sandboxLimitOff        = "off"
	sandboxMinCPUs         = 0.5
	sandboxMinMemoryMiB    = 1 << 10
	sandboxDefaultMinGiB   = 4 // building and testing the hoop client takes 3.4 GiB
	sandboxMemoryFlagUsage = "Memory limit of each new sandbox, for example 8Gi, or off (default: a quarter of the host, at least 4Gi)"
	sandboxCPUsFlagUsage   = "CPU limit of each new sandbox, for example 4, or off (default: half of the host)"
)

// sandboxLimits is what one sandbox may use. Zero is no limit.
type sandboxLimits struct {
	CPUs      float64
	MemoryMiB int64
}

// resolveSandboxLimits reads the settings of the host. An empty one gives the
// default for a host of this size.
func resolveSandboxLimits(cfg sandboxHostConfig, hostCPUs int, hostMiB int64) (sandboxLimits, error) {
	var l sandboxLimits
	switch raw := cfg.SandboxCPUs; raw {
	case "":
		l.CPUs = float64(max(1, hostCPUs/2))
	case sandboxLimitOff:
	default:
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(n >= sandboxMinCPUs && n <= float64(hostCPUs)) {
			return l, fmt.Errorf("invalid --sandbox-cpus %q: give a number from %v to %d (the CPUs of this host), or %s", raw, sandboxMinCPUs, hostCPUs, sandboxLimitOff)
		}
		l.CPUs = n
	}
	switch raw := cfg.SandboxMemory; raw {
	case "":
		gib := max((hostMiB/4+512)>>10, sandboxDefaultMinGiB)
		l.MemoryMiB = min(gib<<10, hostMiB/2)
	case sandboxLimitOff:
	default:
		number, unit := raw, int64(0)
		if n, ok := strings.CutSuffix(raw, "Gi"); ok {
			number, unit = n, 1<<10
		} else if n, ok := strings.CutSuffix(raw, "Mi"); ok {
			number, unit = n, 1
		}
		n, err := strconv.ParseInt(number, 10, 32)
		if err != nil || n*unit < sandboxMinMemoryMiB || n*unit > hostMiB {
			return l, fmt.Errorf("invalid --sandbox-memory %q: give a size from 1Gi to %dMi (the memory of this host), for example 8Gi, or %s", raw, hostMiB, sandboxLimitOff)
		}
		l.MemoryMiB = n * unit
	}
	return l, nil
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
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return sandboxLimits{}, fmt.Errorf("read the memory size of this host: %w", err)
	}
	defer f.Close()
	mib, err := parseSandboxMemTotal(f)
	if err != nil {
		return sandboxLimits{}, err
	}
	return resolveSandboxLimits(cfg, runtime.NumCPU(), mib)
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
// create call, over any that the developer asked for.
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
	limits := map[string]*structpb.Value{}
	if l.CPUs > 0 {
		limits["cpu"] = structpb.NewStringValue(strconv.FormatFloat(l.CPUs, 'f', -1, 64))
	}
	if l.MemoryMiB > 0 {
		limits["memory"] = structpb.NewStringValue(fmt.Sprintf("%dMi", l.MemoryMiB))
	}
	req.Spec.Template.Resources = &structpb.Struct{Fields: map[string]*structpb.Value{
		"limits": structpb.NewStructValue(&structpb.Struct{Fields: limits}),
	}}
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
