package messageboard

import "os"

func preparePrivateFile(_ *os.File, _ string) error {
	return ErrUnavailable
}
