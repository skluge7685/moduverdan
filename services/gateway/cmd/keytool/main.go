// Command keytool prepares the per-installation module signing material.
//
//	keytool init-signing --key-dir DIR --module-dir DIR
//	keytool init-app --app app.json --env .env --realm-template FILE --realm-out FILE [--dev-host HOST]
//	             [--set-name NAME --set-display-name TEXT]
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/moduverdan/moduverdan/internal/appinit"
	"github.com/moduverdan/moduverdan/internal/appname"
	"github.com/moduverdan/moduverdan/internal/keytool"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "keytool:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 && args[0] == "init-app" {
		return initApp(args[1:])
	}
	if len(args) == 0 || args[0] != "init-signing" {
		return fmt.Errorf("usage: keytool init-signing|init-app [flags]")
	}
	flags := flag.NewFlagSet("init-signing", flag.ContinueOnError)
	keyDir := flags.String("key-dir", ".installation", "directory for the private signing key (never commit it)")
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

func initApp(args []string) error {
	flags := flag.NewFlagSet("init-app", flag.ContinueOnError)
	appPath := flags.String("app", "app.json", "application identity file (committed)")
	envPath := flags.String("env", ".env", "env file that receives the derived values")
	realmTemplate := flags.String("realm-template", "deploy/helm/data/files/realm.template.json", "Keycloak realm template")
	realmOut := flags.String("realm-out", ".installation/keycloak/realm.json", "rendered Keycloak realm")
	scaffoldPath := flags.String("scaffold", "scaffold.json", "file declaring the platform release")
	setName := flags.String("set-name", "", "change the application name in app.json")
	setDisplayName := flags.String("set-display-name", "", "change the display name in app.json")
	devHost := flags.String("dev-host", "", "host name or IP a browser uses to reach the stack (default: DEV_HOST in the env file, else localhost)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	app, err := appname.Load(*appPath)
	if err != nil {
		return err
	}
	if *setName != "" || *setDisplayName != "" {
		name, display := app.Name, app.DisplayName
		if *setName != "" {
			name = *setName
		}
		if *setDisplayName != "" {
			display = *setDisplayName
		}
		if app, err = appname.New(name, display); err != nil {
			return err
		}
		if err := app.Save(*appPath); err != nil {
			return err
		}
	}
	values := appinit.EnvValues(app)
	if version, err := appinit.PlatformVersion(*scaffoldPath); err == nil {
		values["PLATFORM_VERSION"] = version
	} else {
		return err
	}
	host := *devHost
	if host == "" {
		host = appinit.ReadEnv(*envPath, "DEV_HOST")
	}
	if host == "" {
		host = appinit.DefaultDevHost
	}
	if err := appinit.ValidateHost(host); err != nil {
		return err
	}
	for name, value := range appinit.DevURLValues(app, host) {
		values[name] = value
	}
	if err := appinit.SetEnv(*envPath, values); err != nil {
		return err
	}
	if err := appinit.RenderRealm(*realmTemplate, *realmOut, app, host); err != nil {
		return err
	}
	fmt.Printf("application %q (%s): database %s, realm %s, browser address http://%s:5173\n", app.Name, app.DisplayName, app.DBName(), app.Name, host)
	return nil
}
