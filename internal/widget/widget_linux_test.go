//go:build linux

package widget

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestReadBatteryFromDir(t *testing.T) {
	dir := t.TempDir()
	bat := filepath.Join(dir, "BAT0")
	if err := os.MkdirAll(bat, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "type"), []byte("Battery"), 0o600); err != nil {
		t.Fatalf("write type: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "capacity"), []byte("55"), 0o600); err != nil {
		t.Fatalf("write capacity: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "status"), []byte("Charging"), 0o600); err != nil {
		t.Fatalf("write status: %v", err)
	}

	info := readBatteryFromDir(dir)
	if !info.Present || info.Percent != 55 || !info.Charging {
		t.Fatalf("info=%+v", info)
	}
}

func TestReadBatteryFromDirEmpty(t *testing.T) {
	dir := t.TempDir()
	info := readBatteryFromDir(dir)
	if info.Present {
		t.Fatalf("expected not present for empty dir, got %+v", info)
	}
}

func TestReadBatteryFromDirMissing(t *testing.T) {
	info := readBatteryFromDir("/nonexistent/path/that/does/not/exist")
	if info.Present {
		t.Fatalf("expected not present for missing dir, got %+v", info)
	}
}

func TestReadBatteryFromDirNonBattery(t *testing.T) {
	dir := t.TempDir()
	ac := filepath.Join(dir, "AC0")
	if err := os.MkdirAll(ac, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ac, "type"), []byte("Mains"), 0o600); err != nil {
		t.Fatalf("write type: %v", err)
	}

	info := readBatteryFromDir(dir)
	if info.Present {
		t.Fatalf("expected not present for non-battery type, got %+v", info)
	}
}

func TestReadBatteryFromDirBadCapacity(t *testing.T) {
	dir := t.TempDir()
	bat := filepath.Join(dir, "BAT0")
	if err := os.MkdirAll(bat, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "type"), []byte("Battery"), 0o600); err != nil {
		t.Fatalf("write type: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "capacity"), []byte("not-a-number"), 0o600); err != nil {
		t.Fatalf("write capacity: %v", err)
	}

	info := readBatteryFromDir(dir)
	if info.Present {
		t.Fatalf("expected not present for bad capacity, got %+v", info)
	}
}

func TestReadBatteryFromDirNoCapacity(t *testing.T) {
	dir := t.TempDir()
	bat := filepath.Join(dir, "BAT0")
	if err := os.MkdirAll(bat, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "type"), []byte("Battery"), 0o600); err != nil {
		t.Fatalf("write type: %v", err)
	}
	// No capacity file written.

	info := readBatteryFromDir(dir)
	if info.Present {
		t.Fatalf("expected not present for missing capacity, got %+v", info)
	}
}

func TestReadBatteryFromDirNoTypeFile(t *testing.T) {
	dir := t.TempDir()
	bat := filepath.Join(dir, "BAT0")
	if err := os.MkdirAll(bat, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// No type file written, only capacity.
	if err := os.WriteFile(filepath.Join(bat, "capacity"), []byte("80"), 0o600); err != nil {
		t.Fatalf("write capacity: %v", err)
	}

	info := readBatteryFromDir(dir)
	if info.Present {
		t.Fatalf("expected not present for missing type file, got %+v", info)
	}
}

func TestReadBatteryFromDirFullStatus(t *testing.T) {
	dir := t.TempDir()
	bat := filepath.Join(dir, "BAT0")
	if err := os.MkdirAll(bat, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "type"), []byte("Battery"), 0o600); err != nil {
		t.Fatalf("write type: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "capacity"), []byte("100"), 0o600); err != nil {
		t.Fatalf("write capacity: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "status"), []byte("Full"), 0o600); err != nil {
		t.Fatalf("write status: %v", err)
	}

	info := readBatteryFromDir(dir)
	if !info.Present || info.Percent != 100 || !info.Charging {
		t.Fatalf("info=%+v", info)
	}
}

func TestReadBatteryFromDirDischargingStatus(t *testing.T) {
	dir := t.TempDir()
	bat := filepath.Join(dir, "BAT0")
	if err := os.MkdirAll(bat, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "type"), []byte("Battery"), 0o600); err != nil {
		t.Fatalf("write type: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "capacity"), []byte("42"), 0o600); err != nil {
		t.Fatalf("write capacity: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bat, "status"), []byte("Discharging"), 0o600); err != nil {
		t.Fatalf("write status: %v", err)
	}

	info := readBatteryFromDir(dir)
	if !info.Present || info.Percent != 42 || info.Charging {
		t.Fatalf("info=%+v", info)
	}
}

func TestReadBatteryFromDirCombinesSystemBatteries(t *testing.T) {
	type attrs map[string]string // sysfs file -> content
	tests := []struct {
		name     string
		supplies map[string]attrs
		want     BatteryInfo
	}{
		{"desktop with a mouse and a headset", map[string]attrs{
			"hidpp_battery_0": {"type": "Battery", "scope": "Device", "capacity": "12", "status": "Discharging"},
			"headset":         {"type": "Battery", "scope": "Device", "capacity": "100", "status": "Full"},
		}, BatteryInfo{}},
		{"mouse listed before the laptop battery", map[string]attrs{
			"AAA_mouse": {"type": "Battery", "scope": "Device", "capacity": "12", "status": "Discharging"},
			"BAT0":      {"type": "Battery", "scope": "System", "capacity": "80", "status": "Charging"},
		}, BatteryInfo{Percent: 80, Charging: true, Present: true}},
		{"weighted by energy", map[string]attrs{
			"BAT0": {"type": "Battery", "capacity": "0", "energy_full": "20000000", "status": "Discharging"},
			"BAT1": {"type": "Battery", "capacity": "100", "energy_full": "60000000", "status": "Unknown"},
		}, BatteryInfo{Percent: 75, Present: true}},
		{"weighted by charge", map[string]attrs{
			"BAT0": {"type": "Battery", "capacity": "40", "charge_full": "3000000"},
			"BAT1": {"type": "Battery", "capacity": "80", "charge_full": "1000000"},
		}, BatteryInfo{Percent: 50, Present: true}},
		{"sizes in different units", map[string]attrs{
			"BAT0": {"type": "Battery", "capacity": "40", "energy_full": "20000000"},
			"BAT1": {"type": "Battery", "capacity": "80", "charge_full": "4000000"},
		}, BatteryInfo{Percent: 60, Present: true}},
		{"sizes unknown", map[string]attrs{
			"BAT0": {"type": "Battery", "capacity": "40"},
			"BAT1": {"type": "Battery", "capacity": "80"},
		}, BatteryInfo{Percent: 60, Present: true}},
		{"plugged in, charging one at a time", map[string]attrs{
			"BAT0": {"type": "Battery", "capacity": "50", "status": "Not charging"},
			"BAT1": {"type": "Battery", "capacity": "50", "status": "Charging"},
		}, BatteryInfo{Percent: 50, Charging: true, Present: true}},
		{"on battery, the idle one still full", map[string]attrs{
			"BAT0": {"type": "Battery", "capacity": "100", "status": "Full"},
			"BAT1": {"type": "Battery", "capacity": "50", "status": "Discharging"},
		}, BatteryInfo{Percent: 75, Present: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for supply, files := range tt.supplies {
				if err := os.Mkdir(filepath.Join(dir, supply), 0o700); err != nil {
					t.Fatal(err)
				}
				for name, content := range files {
					if err := os.WriteFile(filepath.Join(dir, supply, name), []byte(content+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if got := readBatteryFromDir(dir); got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCPUMeterReportsCurrentUsage(t *testing.T) {
	// The counters of a machine that has been up for days at 5% load.
	lines := []string{"cpu  5000000 0 0 95000000 0 0 0 0 0 0"}
	read := func() cpuTicks {
		line := lines[0]
		lines = lines[1:]
		return parseCPUTicks(line)
	}
	var cpu cpuMeter
	for _, step := range []struct {
		name, line string
		want       float64
	}{
		{"first call reads twice", "cpu  5000100 0 0 95000100 0 0 0 0 0 0", 50},
		{"all cores busy", "cpu  5000900 0 0 95000100 0 0 0 0 0 0", 100},
		{"idle", "cpu  5000900 0 0 95000900 0 0 0 0 0 0", 0},
		{"waiting for the disk", "cpu  5000900 0 0 95000900 800 0 0 0 0 0", 0},
		{"half busy with a virtual machine", "cpu  5001300 0 0 95001300 800 0 0 0 400 0", 50},
		{"busy while iowait steps back", "cpu  5002100 0 0 95001300 700 0 0 0 400 0", 100},
	} {
		lines = append(lines, step.line)
		if got := cpu.usage(read); math.Abs(got-step.want) > 0.001 {
			t.Errorf("%s: usage=%.3f%%, want %.0f%%", step.name, got, step.want)
		}
	}
}

func TestCPUMeterUnreadableStat(t *testing.T) {
	var cpu cpuMeter
	if got := cpu.usage(func() cpuTicks { return cpuTicks{} }); got != 0 {
		t.Fatalf("usage=%v, want 0", got)
	}
}

func TestParseCPUTicks(t *testing.T) {
	got := parseCPUTicks("cpu  100 50 50 300 20 5 5 10 60 40\ncpu0 1 1 1 1 1 1 1 1 1 1\n")
	if want := (cpuTicks{total: 540, idle: 320}); got != want {
		t.Fatalf("ticks=%+v, want %+v", got, want)
	}
}

func TestParseCPUTicksEmpty(t *testing.T) {
	got := parseCPUTicks("")
	if got != (cpuTicks{}) {
		t.Fatalf("expected no ticks for empty input, got %+v", got)
	}
}

func TestParseCPUTicksBadFormat(t *testing.T) {
	got := parseCPUTicks("notcpu 100 200 300 400\n")
	if got != (cpuTicks{}) {
		t.Fatalf("expected no ticks for bad format, got %+v", got)
	}
}

func TestParseCPUTicksTooFewFields(t *testing.T) {
	got := parseCPUTicks("cpu 100\n")
	if got != (cpuTicks{}) {
		t.Fatalf("expected no ticks for too few fields, got %+v", got)
	}
}

func TestParseMemoryInfo(t *testing.T) {
	data := "MemTotal:       2048000 kB\nMemAvailable:   1024000 kB\n"
	used, total := parseMemoryInfo(data)
	if math.Abs(total-1.953125) > 1e-6 {
		t.Fatalf("total=%v", total)
	}
	if math.Abs(used-0.9765625) > 1e-6 {
		t.Fatalf("used=%v", used)
	}
}

func TestParseMemoryInfoEmpty(t *testing.T) {
	used, total := parseMemoryInfo("")
	if used != 0 || total != 0 {
		t.Fatalf("expected 0,0 for empty input, got %v,%v", used, total)
	}
}

func TestParseMemoryInfoPartial(t *testing.T) {
	// Only MemTotal, no MemAvailable.
	data := "MemTotal:       2048000 kB\n"
	used, total := parseMemoryInfo(data)
	if math.Abs(total-1.953125) > 1e-6 {
		t.Fatalf("total=%v", total)
	}
	// used = (memTotal - 0) / 1024 / 1024
	if math.Abs(used-1.953125) > 1e-6 {
		t.Fatalf("used=%v", used)
	}
}
