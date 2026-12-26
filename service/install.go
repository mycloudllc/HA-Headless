package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const blkFlsBuf = 0x1261

type counter struct {
	r  io.Reader
	n  int64
	fn func(int64)
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	c.fn(c.n)
	return n, err
}

// checkImage compares the bundled image with its checksum, before any erasing.
func checkImage(image string, progress func(float64)) error {
	want := strings.Fields(readTrim(image + ".sha256"))
	if len(want) == 0 {
		return errors.New("The Home Assistant OS image on the USB stick has no checksum.")
	}
	f, err := os.Open(image)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, &counter{r: f, fn: func(n int64) { progress(float64(n) / float64(st.Size())) }}); err != nil {
		return fmt.Errorf("Couldn't read the USB stick: %w", err)
	}
	if hex.EncodeToString(h.Sum(nil)) != want[0] {
		return errors.New("The Home Assistant OS image on the USB stick is damaged. Write the stick again. Nothing on this PC was changed.")
	}
	return nil
}

// writeImage erases dev and writes the image, then reads it back to compare.
func writeImage(image, dev string, size int64, progress, verify func(float64)) error {
	in, err := os.Open(image)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	// O_EXCL fails if anything on the drive is mounted or in use.
	disk, err := os.OpenFile(dev, os.O_RDWR|syscall.O_EXCL, 0)
	if err != nil {
		return fmt.Errorf("The drive is in use: %w", err)
	}
	defer disk.Close()

	// Old partition tables and RAID labels at either end can break the first boot.
	zero := make([]byte, 4<<20)
	if _, err := disk.WriteAt(zero, 0); err != nil {
		return fmt.Errorf("Couldn't write to the drive: %w", err)
	}
	if _, err := disk.WriteAt(zero, size-int64(len(zero))); err != nil {
		return fmt.Errorf("Couldn't write to the drive: %w", err)
	}

	xz := exec.Command("xz", "-dc", "-T0", "--memlimit-mt-decompress=600MiB")
	xz.Stdin = &counter{r: in, fn: func(n int64) { progress(float64(n) / float64(st.Size())) }}
	var xzErr strings.Builder
	xz.Stderr = &xzErr
	out, err := xz.StdoutPipe()
	if err != nil {
		return err
	}
	if err := xz.Start(); err != nil {
		return err
	}
	h := sha256.New()
	buf := make([]byte, 4<<20)
	var off int64
	for {
		n, rerr := io.ReadFull(out, buf)
		if n > 0 {
			h.Write(buf[:n])
			if _, err := disk.WriteAt(buf[:n], off); err != nil {
				xz.Process.Kill()
				xz.Wait()
				return fmt.Errorf("Couldn't write to the drive: %w", err)
			}
			off += int64(n)
			if off%(64<<20) == 0 {
				syscall.Fdatasync(int(disk.Fd())) // keeps the progress bar honest
			}
		}
		if rerr != nil {
			break // EOF; xz.Wait reports real failures
		}
	}
	if err := xz.Wait(); err != nil {
		return fmt.Errorf("Couldn't unpack the image: %v %s", err, xzErr.String())
	}
	if err := disk.Sync(); err != nil {
		return fmt.Errorf("Couldn't finish writing to the drive: %w", err)
	}

	syscall.Syscall(syscall.SYS_IOCTL, disk.Fd(), blkFlsBuf, 0) // read from the drive, not from memory
	back := sha256.New()
	r := &counter{r: io.NewSectionReader(disk, 0, off), fn: func(n int64) { verify(float64(n) / float64(off)) }}
	if _, err := io.CopyBuffer(back, struct{ io.Reader }{r}, buf); err != nil {
		return fmt.Errorf("Couldn't read the drive back: %w", err)
	}
	if string(back.Sum(nil)) != string(h.Sum(nil)) {
		return errors.New("The drive didn't store the data correctly. It may be failing.")
	}
	return nil
}

// addWifi puts the profile in CONFIG/network on the boot partition. Home
// Assistant OS imports it on first boot and then deletes it from there.
func addWifi(name string, w Wifi) error {
	run(20, "blockdev", "--rereadpt", "/dev/"+name)
	run(20, "udevadm", "settle", "-t", "15")
	part := "/dev/" + partPath(name, 1)
	for i := 0; i < 20; i++ {
		if _, err := os.Stat(part); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	mnt, err := os.MkdirTemp("", "haboot")
	if err != nil {
		return err
	}
	defer os.Remove(mnt)
	if err := syscall.Mount(part, mnt, "vfat", 0, "fmask=0077,dmask=0077"); err != nil {
		return fmt.Errorf("mount %s: %w", part, err)
	}
	body := w.keyfile(w.SSID, "") + "\n[user]\nio.home-assistant.source=installer\nio.home-assistant.import=supervisor\n"
	dir := filepath.Join(mnt, "CONFIG", "network")
	err = os.MkdirAll(dir, 0o755)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(filepath.Join(dir, "wifi.nmconnection"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600); err == nil {
			_, err = f.WriteString(body)
			err = errors.Join(err, f.Sync(), f.Close())
		}
	}
	return errors.Join(err, syscall.Unmount(mnt, 0))
}

var bootEntry = regexp.MustCompile(`(?m)^Boot([0-9A-Fa-f]{4})\*? Home Assistant OS\b`)

// setBootEntry makes the PC start from the new drive, ahead of the USB stick.
func setBootEntry(name string) error {
	out, err := run(20, "efibootmgr")
	if err != nil {
		return errors.New(strings.TrimSpace(out))
	}
	for _, m := range bootEntry.FindAllStringSubmatch(out, -1) {
		run(20, "efibootmgr", "-q", "-b", m[1], "-B")
	}
	out, err = run(20, "efibootmgr", "-c", "-d", "/dev/"+name, "-p", "1", "-L", "Home Assistant OS", "-l", `\EFI\BOOT\bootx64.efi`)
	if err != nil {
		return errors.New(strings.TrimSpace(out))
	}
	return nil
}

func secureBootOn() bool {
	m, _ := filepath.Glob("/sys/firmware/efi/efivars/SecureBoot-*")
	if len(m) == 0 {
		return false
	}
	b, _ := os.ReadFile(m[0])
	return len(b) >= 5 && b[4] == 1
}
