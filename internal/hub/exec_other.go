//go:build !unix

package hub

import "errors"

func execUpdatedBinary(_ string, _ []string) error {
	return errors.New("in-place binary exec restart is only supported on Unix")
}

func checkSocketDirPrivate(_ string) (uint32, error) {
	return 0, nil
}
