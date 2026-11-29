//go:build !windows

package exec

func checkManagedCommand(string) error { return nil }
