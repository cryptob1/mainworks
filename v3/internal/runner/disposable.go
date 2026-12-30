package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Disposable directories: Test Runner job homes and checkouts, snapshot
// checks and isolated-test /scratch directories. A killed run once left a
// 6.2 GiB scratch directory on a trial host (#6064). Each directory has a
// producer-owned lifetime lock, a sibling <dir>.lock held with flock from
// creation until the command and its process group exited and the tree is
// removed. The lock file also carries the ownership marker, outside the
// directory, so a check bound at /scratch can never reach it. A later run
// reclaims a directory only after proving runner ownership and no live
// owner. Everything it cannot prove is preserved.
const (
	jobPrefix       = "mw-job-"
	checkPrefix     = "mw-check-"
	lockSuffix      = ".lock"
	disposableOwner = "mainworks-runner"
	// openPath is O_PATH on Linux amd64 and arm64: a descriptor that names
	// a directory without needing any permission on it.
	openPath = 0o10000000
	// atFDCWD is Linux AT_FDCWD: resolve a relative name from the current
	// working directory. The syscall package does not export it everywhere.
	atFDCWD = -100
)

type disposableMarker struct {
	Owner   string `json:"owner"`
	Name    string `json:"name"`
	Host    string `json:"host,omitempty"`
	PID     int    `json:"pid"`
	Created int64  `json:"created"`
}

type disposable struct {
	Dir  string
	lock *os.File
	once sync.Once
	err  error
}

// newDisposable creates an empty private directory under parent and takes
// its lifetime lock before writing the marker. The descriptor is close on
// exec, so the lock belongs to this process alone and is released only by
// Release or by the death of this process.
func newDisposable(parent, prefix string) (*disposable, error) {
	dir, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return nil, err
	}
	path := dir + lockSuffix
	lock, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		os.Remove(dir)
		return nil, fmt.Errorf("lifetime lock for %s: %w", dir, err)
	}
	host, _ := os.Hostname()
	data, err := json.Marshal(disposableMarker{Owner: disposableOwner, Name: filepath.Base(dir), Host: host, PID: os.Getpid(), Created: time.Now().Unix()})
	if err == nil {
		// Blocking: a reclaimer may briefly hold it to read the still empty
		// marker, which it never accepts.
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	}
	if err == nil {
		_, err = lock.Write(data)
	}
	if err != nil {
		// Nothing was handed out and the marker is missing or incomplete,
		// which no reclaimer accepts. Remove the still empty directory
		// first and the lock file only once it is gone. A directory that
		// cannot be removed keeps its lock file with the unaccepted marker,
		// so every later run preserves it for the operator.
		if rmErr := os.Remove(dir); rmErr == nil || errors.Is(rmErr, os.ErrNotExist) {
			os.Remove(path)
		}
		lock.Close()
		return nil, fmt.Errorf("lifetime lock for %s: %w", dir, err)
	}
	return &disposable{Dir: dir, lock: lock}, nil
}

// Release removes the tree, then the lock file, and only then drops the
// lock, so no other runner ever sees this directory without a held lock.
// A tree that cannot be removed safely, for example one holding a mount
// point, keeps its lock file and marker so a later run retries after
// unmounting.
func (d *disposable) Release() error {
	if d == nil {
		return nil
	}
	d.once.Do(func() {
		d.err = removeTree(d.Dir, systemMounts)
		if d.err == nil || errors.Is(d.err, os.ErrNotExist) {
			d.err = os.Remove(d.Dir + lockSuffix)
		}
		d.lock.Close()
	})
	return d.err
}

// reclaimDisposable removes directories that killed runs left under parent
// and returns their names. The error reports abandoned directories whose
// ownership was proven but which had to be preserved, for example because
// they hold a mount point, and an unreadable parent.
func reclaimDisposable(parent string, prefixes ...string) ([]string, error) {
	return reclaimWith(parent, systemMounts, prefixes...)
}

func reclaimWith(parent string, mounts func() ([]string, error), prefixes ...string) ([]string, error) {
	entries, err := os.ReadDir(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var reclaimed []string
	var errs []error
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), lockSuffix)
		if !ok || !e.Type().IsRegular() || !slices.ContainsFunc(prefixes, func(p string) bool { return len(name) > len(p) && strings.HasPrefix(name, p) }) {
			continue
		}
		done, err := reclaimOne(parent, name, mounts)
		if done {
			reclaimed = append(reclaimed, name)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return reclaimed, errors.Join(errs...)
}

// reclaimOne proves ownership and the absence of a live owner before it
// removes anything: a regular lock file of this user, an uncontended flock
// held through the removal on the very inode still at that path, and this
// runner's marker naming exactly this directory. The directory must be a
// real directory of this user on the parent's filesystem. Symlinks are
// never followed. Anything unproven is skipped silently and preserved.
func reclaimOne(parent, name string, mounts func() ([]string, error)) (bool, error) {
	path := filepath.Join(parent, name+lockSuffix)
	lock, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, nil
	}
	defer lock.Close()
	var st syscall.Stat_t
	if err = syscall.Fstat(int(lock.Fd()), &st); err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || int(st.Uid) != os.Getuid() {
		return false, nil
	}
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false, nil
	}
	// The owner unlinks its lock file while still holding it. A descriptor
	// opened before that unlink locks a dead inode, never the path.
	if !sameFile(lock, path) {
		return false, nil
	}
	data, err := io.ReadAll(io.LimitReader(lock, 4096))
	var m disposableMarker
	if err != nil || json.Unmarshal(data, &m) != nil || m.Owner != disposableOwner || m.Name != name || m.PID <= 0 {
		return false, nil
	}
	dir := filepath.Join(parent, name)
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Killed after removing the tree and before removing its lock.
	case err != nil || !info.IsDir():
		return false, nil
	default:
		ds, ok := info.Sys().(*syscall.Stat_t)
		ps, perr := os.Stat(parent)
		if !ok || perr != nil || int(ds.Uid) != os.Getuid() {
			return false, nil
		}
		if pst, ok := ps.Sys().(*syscall.Stat_t); !ok || uint64(pst.Dev) != uint64(ds.Dev) {
			return false, nil
		}
		if holdsSelf(dir) {
			return false, fmt.Errorf("abandoned %s kept: it holds the working directory or executable of this runner", dir)
		}
		if err = removeTree(dir, mounts); err != nil {
			return false, fmt.Errorf("abandoned %s kept: %w", dir, err)
		}
	}
	if err = os.Remove(path); err != nil {
		return false, err
	}
	return true, nil
}

// sameFile reports whether the open file is still the inode at path.
func sameFile(f *os.File, path string) bool {
	var held, named syscall.Stat_t
	if syscall.Fstat(int(f.Fd()), &held) != nil || syscall.Lstat(path, &named) != nil {
		return false
	}
	return held.Dev == named.Dev && held.Ino == named.Ino
}

// holdsSelf reports whether dir holds this process's working directory or
// executable. A run started inside scratch that another runner left behind,
// such as a test binary in a disposable checkout, never removes the ground
// it stands on, whatever its lock says.
func holdsSelf(dir string) bool {
	roots := []string{dir}
	if abs, err := filepath.Abs(dir); err == nil {
		roots = append(roots, abs)
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		roots = append(roots, resolved)
	}
	var own []string
	if wd, err := os.Getwd(); err == nil {
		own = append(own, wd)
	}
	if exe, err := os.Executable(); err == nil {
		own = append(own, exe)
	}
	for _, path := range own {
		paths := []string{path}
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			paths = append(paths, resolved)
		}
		for _, p := range paths {
			for _, root := range roots {
				if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
					return true
				}
			}
		}
	}
	return false
}

// removeTree deletes a directory tree without following symlinks, without
// crossing into another filesystem and only when no mount point sits at or
// below it. Directories of this user that lack an owner permission bit,
// such as a read-only Go module cache or a `chmod 000` from candidate
// content, are made accessible from their parent before they are opened,
// so they cannot keep the space forever. Nothing is removed when a check
// fails up front.
func removeTree(dir string, mounts func() ([]string, error)) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory; preserved", dir)
	}
	if mounted, err := mountedAt(dir, mounts); err != nil || mounted {
		if err == nil {
			err = fmt.Errorf("%s holds a mount point; preserved", dir)
		}
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s has no device identity; preserved", dir)
	}
	dev := uint64(st.Dev)
	if info.Mode().Perm()&0700 != 0700 {
		if err = ownerAccess(atFDCWD, dir, dev); err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	err = clearTree(root, ".", dev)
	root.Close()
	if err != nil {
		return err
	}
	return os.Remove(dir)
}

// clearTree removes everything below name. Every entry, file or directory,
// must be on the tree's own device: a bind mount from another filesystem
// that the mount table did not show still stops the removal. Child
// directories get their owner bits back through the parent before they
// are opened, because a directory without them cannot be opened at all.
func clearTree(root *os.Root, name string, dev uint64) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	dirs := map[string]bool{}
	for i := 0; err == nil && i < len(entries); i++ {
		child := filepath.Join(name, entries[i].Name())
		info, e := root.Lstat(child)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			err = e
			break
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || uint64(st.Dev) != dev {
			err = fmt.Errorf("%s crosses into another filesystem; preserved", child)
			break
		}
		if !info.IsDir() {
			continue
		}
		dirs[child] = true
		if info.Mode().Perm()&0700 != 0700 {
			if e = ownerAccess(int(f.Fd()), entries[i].Name(), dev); e != nil {
				err = fmt.Errorf("%s: %w", child, e)
			}
		}
	}
	f.Close()
	if err != nil {
		return err
	}
	for _, e := range entries {
		child := filepath.Join(name, e.Name())
		if dirs[child] {
			if err = clearTree(root, child, dev); err != nil {
				return err
			}
		}
		if err = root.Remove(child); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ownerAccess restores the owner's permission bits on the directory name
// below dirfd. It names the directory with O_PATH and O_NOFOLLOW, which
// needs no permission on it and never follows a symlink, checks that it is
// a directory of this user on the tree's device, and changes the mode of
// exactly that inode through its descriptor.
func ownerAccess(dirfd int, name string, dev uint64) error {
	fd, err := syscall.Openat(dirfd, name, openPath|syscall.O_NOFOLLOW|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err = syscall.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR || int(st.Uid) != os.Getuid() || uint64(st.Dev) != dev {
		return errors.New("not a directory of this user on the tree's filesystem; preserved")
	}
	return os.Chmod("/proc/self/fd/"+strconv.Itoa(fd), os.FileMode(st.Mode&0777)|0700)
}

// systemMounts lists the mount points of this mount namespace. An
// unreadable table preserves everything rather than guessing.
func systemMounts() ([]string, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return parseMountInfo(string(data)), nil
}

// parseMountInfo returns the mount point field of each mountinfo line.
func parseMountInfo(table string) []string {
	var points []string
	for _, line := range strings.Split(table, "\n") {
		if fields := strings.Fields(line); len(fields) > 4 {
			points = append(points, filepath.Clean(unescapeMount(fields[4])))
		}
	}
	return points
}

// unescapeMount decodes the octal escapes the kernel writes for spaces,
// tabs, newlines and backslashes.
func unescapeMount(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// mountedAt reports a mount point at or below dir. The kernel writes mount
// points as resolved absolute paths, so dir is compared both as given and
// with its symlinks resolved. Mount points are never stat'ed: an
// unresponsive network mount must not hang the runner.
func mountedAt(dir string, mounts func() ([]string, error)) (bool, error) {
	points, err := mounts()
	if err != nil {
		return false, fmt.Errorf("mount table unreadable, %s preserved: %w", dir, err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false, err
	}
	paths := []string{abs}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != abs {
		paths = append(paths, resolved)
	}
	for _, point := range points {
		point = filepath.Clean(point)
		for _, path := range paths {
			if point == path || strings.HasPrefix(point, path+"/") {
				return true, nil
			}
		}
	}
	return false, nil
}
