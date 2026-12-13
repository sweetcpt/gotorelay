//go:build !linux

package media

import "errors"

func diskAvailable(string) (int64, error) {
	return 0, errors.New("disk probe requires Linux")
}
