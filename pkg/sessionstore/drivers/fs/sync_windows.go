//go:build windows

package fs

// syncDir is a no-op: Windows cannot fsync a directory, and NTFS journals
// directory entries itself.
func syncDir(string) error { return nil }
