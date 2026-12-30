package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

// selectMessageCheckout retains the checkout and its Git directory so their
// file identities cannot be reused while a scoped command is in flight.
func selectMessageCheckout(ctx context.Context, service *worktreecollab.Service, selector string) (bool, func(), error) {
	checkout, err := service.Ports.Resolve(ctx, selector)
	if err != nil {
		return false, nil, err
	}
	var held []*os.File
	closeAll := func() {
		for _, file := range held {
			_ = file.Close()
		}
	}
	paths := []string{checkout.Root, checkout.GitDir}
	for _, path := range paths {
		file, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(path, false)
		if err != nil {
			closeAll()
			return false, nil, err
		}
		held = append(held, file)
	}
	board, incarnation, err := service.Store.MessageBoardSelection(checkout)
	if err != nil {
		closeAll()
		return false, nil, err
	}
	service.Store.CheckSelection = func(actual worktreecollab.Checkout, state worktreecollab.State, found bool) error {
		if actual != checkout || board != (state.Pilot != nil) ||
			(board && (!found || state.Pilot.CheckoutID != incarnation)) {
			return fmt.Errorf("message checkout changed after authority selection")
		}
		for index, path := range paths {
			current, err := os.Lstat(path)
			original, statErr := held[index].Stat()
			if err != nil || statErr != nil || !os.SameFile(original, current) {
				return fmt.Errorf("message checkout changed after authority selection")
			}
		}
		return nil
	}
	return board, closeAll, nil
}
