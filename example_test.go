package depot_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/danielgtmn/depot"
	"github.com/danielgtmn/depot/local"
)

func Example() {
	dir, _ := os.MkdirTemp("", "depot-example")
	defer os.RemoveAll(dir)

	// Any backend: local.New, s3.New or sftp.New.
	var store depot.Store
	store, err := local.New(dir)
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()

	body := "hello"
	if err := store.Put(ctx, "greetings/en", strings.NewReader(body), int64(len(body)), nil); err != nil {
		fmt.Println(err)
		return
	}
	rc, err := store.Get(ctx, "greetings/en")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer rc.Close()
	data, _ := io.ReadAll(rc)
	fmt.Println(string(data))

	_, err = store.Stat(ctx, "greetings/de")
	fmt.Println(errors.Is(err, depot.ErrNotFound))
	// Output:
	// hello
	// true
}

// PutNew stores a blob only if the name is free: of several processes
// taking the same lock, one wins.
func ExampleStore_putNew() {
	dir, _ := os.MkdirTemp("", "depot-example")
	defer os.RemoveAll(dir)
	store, _ := local.New(dir)
	ctx := context.Background()

	take := func(owner string) error {
		return store.PutNew(ctx, "locks/backup", strings.NewReader(owner), int64(len(owner)), nil)
	}
	fmt.Println(take("host-a"))
	fmt.Println(errors.Is(take("host-b"), depot.ErrExists))
	// Output:
	// <nil>
	// true
}
