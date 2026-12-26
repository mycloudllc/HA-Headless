package main

// Finds drives that are safe to offer as install targets. The rules follow the
// official Home Assistant live installer: never USB sticks, SD cards, the
// medium we booted from, drives that are too small, or 4K-native drives.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// "32 GB" drives report slightly less, so allow 5%.
const minDriveBytes = 32_000_000_000 - 32_000_000_000/20

type Drive struct {
	ID      string `json:"id"` // name + size + serial, re-checked right before erasing
	Name    string `json:"name"`
	Model   string `json:"model"`
	Kind    string `json:"kind"`
	Bytes   uint64 `json:"bytes"`
	Content string `json:"content"`           // what's on it now, for the erase warning
	Problem string `json:"problem,omitempty"` // set when it can't be used
}

var driveName = regexp.MustCompile(`^(sd[a-z]+|vd[a-z]+|nvme\d+n\d+|mmcblk\d+)$`)

func readTrim(p ...string) string {
	b, _ := os.ReadFile(filepath.Join(p...))
	return strings.TrimSpace(string(b))
}

func partPath(disk string, n int) string {
	if c := disk[len(disk)-1]; c >= '0' && c <= '9' {
		return fmt.Sprintf("%sp%d", disk, n)
	}
	return fmt.Sprintf("%s%d", disk, n)
}

// listDrives scans sys (normally /sys/block). boot is the disk we run from.
func listDrives(sys, boot string, content func(name string) string) []Drive {
	out := []Drive{}
	entries, _ := os.ReadDir(sys)
	for _, e := range entries {
		n := e.Name()
		if !driveName.MatchString(n) || n == boot {
			continue
		}
		dir := filepath.Join(sys, n)
		link, err := filepath.EvalSymlinks(dir)
		if err != nil || strings.Contains(link, "/usb") {
			continue
		}
		kind := map[byte]string{'s': "SATA", 'v': "Virtual", 'n': "NVMe", 'm': "eMMC"}[n[0]]
		if kind == "eMMC" && readTrim(dir, "device/type") != "MMC" {
			continue // SD card
		}
		sectors, _ := strconv.ParseUint(readTrim(dir, "size"), 10, 64)
		if sectors == 0 || readTrim(dir, "ro") == "1" {
			continue
		}
		model := strings.Join(strings.Fields(readTrim(dir, "device/vendor")+" "+readTrim(dir, "device/model")), " ")
		switch kind {
		case "SATA":
			model = strings.TrimPrefix(model, "ATA ")
		case "NVMe":
			model = readTrim(dir, "device/model")
		case "eMMC":
			model = readTrim(dir, "device/name")
		case "Virtual":
			model = "Virtual disk"
		}
		if model == "" {
			model = "Unknown drive"
		}
		serial := readTrim(dir, "device/serial")
		if serial == "" {
			serial = readTrim(dir, "device/wwid")
		}
		d := Drive{Name: n, Model: model, Kind: kind, Bytes: sectors * 512,
			ID: fmt.Sprintf("%s|%d|%s", n, sectors, serial)}
		if d.Bytes < minDriveBytes {
			d.Problem = "Too small. Home Assistant OS needs a 32 GB drive."
		} else if readTrim(dir, "queue/logical_block_size") != "512" {
			d.Problem = "This drive uses 4K sectors, which the Home Assistant OS image can't boot from."
		}
		if content != nil {
			d.Content = content(n)
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// parentDisk maps a partition or disk device path to its whole-disk name.
func parentDisk(dev string) string {
	name := filepath.Base(dev)
	p, err := filepath.EvalSymlinks("/sys/class/block/" + name)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(filepath.Join(p, "partition")); err == nil {
		return filepath.Base(filepath.Dir(p))
	}
	return name
}

// driveContent describes what is on a drive now, e.g. "Windows".
func driveContent(name string) string {
	out, _ := run(10, "lsblk", "-nro", "FSTYPE,LABEL,PARTLABEL", "/dev/"+name)
	l := strings.ToLower(out)
	switch {
	case strings.Contains(l, "hassos"):
		return "an existing Home Assistant OS"
	case strings.Contains(l, "microsoft") || strings.Contains(l, "ntfs") || strings.Contains(l, "bitlocker"):
		return "Windows or Windows files"
	case strings.Contains(l, "ext4") || strings.Contains(l, "btrfs") || strings.Contains(l, "xfs") || strings.Contains(l, "lvm"):
		return "Linux or Linux files"
	case strings.Contains(l, "apfs") || strings.Contains(l, "hfs"):
		return "macOS files"
	case strings.TrimSpace(out) == "":
		return "nothing we recognize"
	}
	return "existing files"
}
