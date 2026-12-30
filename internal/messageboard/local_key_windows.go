package messageboard

import (
	"context"
	"os"
)

func LocalKey(string, bool) ([]byte, error) { return nil, ErrUnavailable }

func openLocalDirectory(string) (*os.File, error) { return nil, ErrUnavailable }

func LocalBoardFormat(string) (bool, error) { return false, ErrUnavailable }

func verifyExistingLocalBoard(context.Context, *os.File, string) error { return ErrUnavailable }
