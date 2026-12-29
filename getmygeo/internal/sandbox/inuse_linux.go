//go:build linux

package sandbox

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func checkRootFileInUse(root *os.Root, rel string) (*FileHolder, error) {
	info, err := root.Lstat(filepath.ToSlash(rel))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("sandbox: lstat %s: %w", rel, err)
	}
	if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, nil
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, nil
	}
	return checkInodeInUse(uint64(st.Dev), st.Ino), nil
}

func checkInodeInUse(targetDev, targetIno uint64) *FileHolder {
	procEntries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	wantMaj, wantMin := linuxMajorMinor(targetDev)

	for _, entry := range procEntries {
		if !entry.IsDir() {
			continue
		}
		pidStr := entry.Name()
		pid, perr := strconv.Atoi(pidStr)
		if perr != nil || pid <= 0 {
			continue
		}

		if holder := checkProcFD(pid, pidStr, targetDev, targetIno); holder != nil {
			return holder
		}
		if holder := checkProcMaps(pid, pidStr, wantMaj, wantMin, targetIno); holder != nil {
			return holder
		}
	}
	return nil
}

func checkProcFD(pid int, pidStr string, targetDev, targetIno uint64) *FileHolder {
	fdDir := "/proc/" + pidStr + "/fd"
	fds, err := os.ReadDir(fdDir)
	if err != nil {
		return nil
	}
	for _, fd := range fds {
		fdPath := fdDir + "/" + fd.Name()
		link, lerr := os.Readlink(fdPath)
		if lerr != nil || !strings.HasPrefix(link, "/") {
			continue
		}
		if strings.HasPrefix(link, "/dev/") || strings.HasPrefix(link, "/proc/") || strings.HasPrefix(link, "/sys/") {
			continue
		}
		fi, serr := os.Stat(fdPath)
		if serr != nil {
			continue
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		if uint64(st.Dev) == targetDev && st.Ino == targetIno {
			return &FileHolder{
				PID:  pid,
				Comm: readProcComm(pidStr),
				Via:  "fd",
			}
		}
	}
	return nil
}

func checkProcMaps(pid int, pidStr string, wantMaj, wantMin uint32, targetIno uint64) *FileHolder {
	f, err := os.Open("/proc/" + pidStr + "/maps")
	if err != nil {
		return nil
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		ino, ierr := strconv.ParseUint(fields[4], 10, 64)
		if ierr != nil || ino != targetIno {
			continue
		}
		majHex, minHex, ok := strings.Cut(fields[3], ":")
		if !ok {
			continue
		}
		maj, merr := strconv.ParseUint(majHex, 16, 32)
		min, nerr := strconv.ParseUint(minHex, 16, 32)
		if merr != nil || nerr != nil {
			continue
		}
		if uint32(maj) == wantMaj && uint32(min) == wantMin {
			return &FileHolder{
				PID:  pid,
				Comm: readProcComm(pidStr),
				Via:  "mmap",
			}
		}
	}
	return nil
}

func readProcComm(pidStr string) string {
	b, err := os.ReadFile("/proc/" + pidStr + "/comm")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func linuxMajorMinor(dev uint64) (uint32, uint32) {
	major := uint32(((dev >> 8) & 0xfff) | ((dev >> 32) &^ uint64(0xfff)))
	minor := uint32((dev & 0xff) | ((dev >> 12) &^ uint64(0xff)))
	return major, minor
}
