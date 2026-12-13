package platform

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type ManifestValidator struct {
	schema *jsonschema.Schema
}

func NewManifestValidator(schemaPath string) (*ManifestValidator, error) {
	raw, err := os.ReadFile(schemaPath) //nolint:gosec // operator-supplied configuration path
	if err != nil {
		return nil, fmt.Errorf("read module manifest schema: %w", err)
	}
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("decode module manifest schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("manifest.schema.json", document); err != nil {
		return nil, fmt.Errorf("load module manifest schema: %w", err)
	}
	schema, err := compiler.Compile("manifest.schema.json")
	if err != nil {
		return nil, fmt.Errorf("compile module manifest schema: %w", err)
	}
	return &ManifestValidator{schema: schema}, nil
}

func (v *ManifestValidator) Validate(raw []byte) error {
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		return fmt.Errorf("decode module manifest: %w", err)
	}
	if err := v.schema.Validate(document); err != nil {
		return fmt.Errorf("module manifest violates schema: %w", err)
	}
	return nil
}

type ModuleMenu struct {
	ID         string       `json:"id"`
	Label      string       `json:"label"`
	Path       string       `json:"path"`
	Permission string       `json:"permission,omitempty"`
	Children   []ModuleMenu `json:"children,omitempty"`
}

type ModuleManifestView struct {
	Metadata struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"metadata"`
	Menus []ModuleMenu `json:"menus"`
}

func visibleMenus(menus []ModuleMenu, user User, granted []string) []ModuleMenu {
	visible := make([]ModuleMenu, 0, len(menus))
	for _, menu := range menus {
		if menu.Permission != "" && (!hasPermission(granted, menu.Permission) || !user.Can(menu.Permission)) {
			continue
		}
		menu.Children = visibleMenus(menu.Children, user, granted)
		visible = append(visible, menu)
	}
	return visible
}
