//go:build !linux

package main

import "errors"

// clearInheritedCaps has nothing to clear: only Linux hands capabilities on.
func clearInheritedCaps() error {
	return nil
}

func execWithCaps(string, []string, []string) error {
	return errors.New("handing the capabilities to an updated binary needs Linux")
}
