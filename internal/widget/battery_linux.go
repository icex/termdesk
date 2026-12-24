//go:build linux

package widget

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ReadBattery reads battery status from /sys/class/power_supply/.
func ReadBattery() BatteryInfo {
	return readBatteryFromDir("/sys/class/power_supply")
}

// readBatteryFromDir combines the batteries that power the machine itself.
func readBatteryFromDir(dir string) BatteryInfo {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return BatteryInfo{}
	}
	var batteries []string
	var percents []float64
	var charging, discharging bool
	for _, entry := range entries {
		base := filepath.Join(dir, entry.Name())
		// Scope "Device" is the battery of a mouse, keyboard or headset.
		if batteryAttr(base, "type") != "Battery" || batteryAttr(base, "scope") == "Device" {
			continue
		}
		pct, err := strconv.ParseFloat(batteryAttr(base, "capacity"), 64)
		if err != nil {
			continue
		}
		batteries = append(batteries, base)
		percents = append(percents, pct)
		switch batteryAttr(base, "status") {
		case "Charging", "Full":
			charging = true
		case "Discharging":
			discharging = true
		}
	}
	if len(batteries) == 0 {
		return BatteryInfo{}
	}
	var sum, total float64
	for i, size := range batterySizes(batteries) {
		sum += percents[i] * size
		total += size
	}
	// While one battery powers the machine, an idle one may still report Full.
	return BatteryInfo{Percent: sum / total, Charging: charging && !discharging, Present: true}
}

// batterySizes returns the capacity of each battery if all of them report it in
// the same unit, and equal sizes otherwise.
func batterySizes(batteries []string) []float64 {
	for _, unit := range []string{"energy_full", "charge_full"} {
		var sizes []float64
		for _, base := range batteries {
			if size, err := strconv.ParseFloat(batteryAttr(base, unit), 64); err == nil && size > 0 {
				sizes = append(sizes, size)
			}
		}
		if len(sizes) == len(batteries) {
			return sizes
		}
	}
	return slices.Repeat([]float64{1}, len(batteries))
}

func batteryAttr(base, name string) string {
	data, err := os.ReadFile(filepath.Join(base, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
