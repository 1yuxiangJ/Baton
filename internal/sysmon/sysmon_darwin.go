// Package sysmon reads the macOS signals Baton uses for admission control.
package sysmon

/*
#cgo LDFLAGS: -framework CoreGraphics
#include <notify.h>
#include <mach/mach.h>
#include <mach/processor_info.h>
#include <mach/mach_host.h>
#include <CoreGraphics/CoreGraphics.h>

static int thermal_token = -1;

// Returns thermal pressure level (0 nominal .. 4 sleeping) or -1 on error.
static int thermal_level(void) {
	if (thermal_token < 0) {
		if (notify_register_check("com.apple.system.thermalpressurelevel", &thermal_token) != NOTIFY_STATUS_OK) {
			thermal_token = -1;
			return -1;
		}
	}
	uint64_t state = 0;
	if (notify_get_state(thermal_token, &state) != NOTIFY_STATUS_OK) return -1;
	return (int)state;
}

static double idle_seconds(void) {
	return CGEventSourceSecondsSinceLastEventType(kCGEventSourceStateHIDSystemState, kCGAnyInputEventType);
}

// Fills ticks[cpu*4 + {user,system,idle,nice}]; returns cpu count or -1.
static int cpu_ticks(unsigned int *ticks, int max_cpus) {
	natural_t ncpu = 0;
	processor_info_array_t info;
	mach_msg_type_number_t count;
	if (host_processor_info(mach_host_self(), PROCESSOR_CPU_LOAD_INFO, &ncpu, &info, &count) != KERN_SUCCESS) return -1;
	int n = (int)ncpu < max_cpus ? (int)ncpu : max_cpus;
	for (int i = 0; i < n; i++) {
		ticks[i*4+0] = info[i*CPU_STATE_MAX + CPU_STATE_USER];
		ticks[i*4+1] = info[i*CPU_STATE_MAX + CPU_STATE_SYSTEM];
		ticks[i*4+2] = info[i*CPU_STATE_MAX + CPU_STATE_IDLE];
		ticks[i*4+3] = info[i*CPU_STATE_MAX + CPU_STATE_NICE];
	}
	vm_deallocate(mach_task_self(), (vm_address_t)info, count * sizeof(integer_t));
	return n;
}
*/
import "C"

import (
	"encoding/binary"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// MemPressure mirrors kern.memorystatus_vm_pressure_level.
type MemPressure int

const (
	MemNormal   MemPressure = 1
	MemWarn     MemPressure = 2
	MemCritical MemPressure = 4
)

func (p MemPressure) String() string {
	switch p {
	case MemNormal:
		return "normal"
	case MemWarn:
		return "warn"
	case MemCritical:
		return "critical"
	}
	return fmt.Sprintf("unknown(%d)", int(p))
}

// Thermal mirrors com.apple.system.thermalpressurelevel.
type Thermal int

func (t Thermal) String() string {
	names := []string{"nominal", "moderate", "heavy", "trapping", "sleeping"}
	if t >= 0 && int(t) < len(names) {
		return names[t]
	}
	return fmt.Sprintf("unknown(%d)", int(t))
}

type Snapshot struct {
	MemPressure MemPressure   `json:"mem_pressure"`
	MemFreePct  int           `json:"mem_free_pct"` // kern.memorystatus_level
	SwapUsedMB  uint64        `json:"swap_used_mb"`
	SwapTotalMB uint64        `json:"swap_total_mb"`
	Thermal     Thermal       `json:"thermal"`
	UserIdle    time.Duration `json:"user_idle_ns"`
	Load1       float64       `json:"load1"`
}

func Read() (Snapshot, error) {
	var s Snapshot
	p, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return s, fmt.Errorf("memory pressure: %w", err)
	}
	s.MemPressure = MemPressure(p)
	if lvl, err := unix.SysctlUint32("kern.memorystatus_level"); err == nil {
		s.MemFreePct = int(lvl)
	}
	if raw, err := unix.SysctlRaw("vm.swapusage"); err == nil && len(raw) >= 24 {
		// struct xsw_usage { u_int64_t total, avail, used; ... }
		s.SwapTotalMB = binary.LittleEndian.Uint64(raw[0:8]) >> 20
		s.SwapUsedMB = binary.LittleEndian.Uint64(raw[16:24]) >> 20
	}
	s.Thermal = Thermal(C.thermal_level())
	s.UserIdle = time.Duration(float64(C.idle_seconds()) * float64(time.Second))
	if raw, err := unix.SysctlRaw("vm.loadavg"); err == nil && len(raw) >= 24 {
		// struct loadavg { fixpt_t ldavg[3]; long fscale; } (fixpt_t = uint32)
		l1 := binary.LittleEndian.Uint32(raw[0:4])
		scale := binary.LittleEndian.Uint64(raw[16:24])
		if scale > 0 {
			s.Load1 = float64(l1) / float64(scale)
		}
	}
	return s, nil
}

// Topology describes the Apple Silicon core clusters.
type Topology struct {
	NCPU   int
	PCores int // perflevel0
	ECores int // perflevel1
}

func ReadTopology() Topology {
	t := Topology{}
	if v, err := unix.SysctlUint32("hw.ncpu"); err == nil {
		t.NCPU = int(v)
	}
	if v, err := unix.SysctlUint32("hw.perflevel0.logicalcpu"); err == nil {
		t.PCores = int(v)
	}
	if v, err := unix.SysctlUint32("hw.perflevel1.logicalcpu"); err == nil {
		t.ECores = int(v)
	}
	return t
}

// CPUTicks is a raw per-cpu tick sample.
type CPUTicks [][4]uint32

func ReadCPUTicks() (CPUTicks, error) {
	const maxCPU = 256
	buf := make([]C.uint, maxCPU*4)
	n := int(C.cpu_ticks((*C.uint)(unsafe.Pointer(&buf[0])), maxCPU))
	if n < 0 {
		return nil, fmt.Errorf("host_processor_info failed")
	}
	out := make(CPUTicks, n)
	for i := 0; i < n; i++ {
		for j := 0; j < 4; j++ {
			out[i][j] = uint32(buf[i*4+j])
		}
	}
	return out, nil
}

// Busy returns per-cpu utilisation in [0,1] between two samples.
func Busy(a, b CPUTicks) []float64 {
	n := min(len(a), len(b))
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		var d [4]float64
		for j := 0; j < 4; j++ {
			d[j] = float64(b[i][j] - a[i][j]) // uint32 wraparound-safe
		}
		total := d[0] + d[1] + d[2] + d[3]
		if total > 0 {
			out[i] = (d[0] + d[1] + d[3]) / total
		}
	}
	return out
}
