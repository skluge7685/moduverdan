// Command keytool prepares the per-installation module signing material.
//
//	keytool init-signing --key-dir DIR --module-dir DIR
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/moduverdan/moduverdan/internal/keytool"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "keytool:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] != "init-signing" {
		return fmt.Errorf("usage: keytool init-signing --key-dir DIR --module-dir DIR")
	}
	flags := flag.NewFlagSet("init-signing", flag.ContinueOnError)
	keyDir := flags.String("key-dir", ".moduverdan", "directory for the private signing key (never commit it)")
	moduleDir := flags.String("module-dir", "modules/reference", "module bundle directory containing manifest.json")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}

	key, created, err := keytool.EnsureSigningKey(filepath.Join(*keyDir, "module-signing.key"))
	if err != nil {
		return err
	}
	if err := keytool.SignManifest(key,
		filepath.Join(*moduleDir, "manifest.json"),
		filepath.Join(*moduleDir, "manifest.sig"),
		filepath.Join(*moduleDir, "trust-anchor.pub")); err != nil {
		return err
	}
	if created {
		fmt.Println("created a new module signing key in", *keyDir)
	} else {
		fmt.Println("reused the existing module signing key in", *keyDir)
	}
	fmt.Println("signed", filepath.Join(*moduleDir, "manifest.json"))
	return nil
}
