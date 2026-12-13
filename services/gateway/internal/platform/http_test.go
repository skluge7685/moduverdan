package platform

import (
	"reflect"
	"testing"
)

func TestValidateApprovals(t *testing.T) {
	got, err := validateApprovals(
		[]string{"reference.read", "reference.write"},
		[]string{"reference.read"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"reference.read"}) {
		t.Fatalf("unexpected granted permissions: %#v", got)
	}

	for _, test := range []struct {
		name      string
		requested []string
		approved  []string
	}{
		{name: "permission not requested", requested: []string{"reference.read"}, approved: []string{"reference.admin"}},
		{name: "duplicate approval", requested: []string{"reference.read"}, approved: []string{"reference.read", "reference.read"}},
		{name: "empty approval", requested: []string{"reference.read"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := validateApprovals(test.requested, test.approved); err == nil {
				t.Fatal("expected approval validation error")
			}
		})
	}
}

func TestVisibleMenusEnforceBothUserAndModuleGrants(t *testing.T) {
	menus := []ModuleMenu{
		{
			ID:         "home",
			Label:      "Home",
			Path:       "/reference",
			Permission: "reference.read",
			Children: []ModuleMenu{{
				ID:         "settings",
				Label:      "Settings",
				Path:       "/reference/settings",
				Permission: "reference.admin",
			}},
		},
	}
	user := User{Permissions: []string{"reference.read", "reference.admin"}}
	visible := visibleMenus(menus, user, []string{"reference.read"})
	if len(visible) != 1 || len(visible[0].Children) != 0 {
		t.Fatalf("menu should honor the module's granted permissions: %#v", visible)
	}
	visible = visibleMenus(menus, User{Permissions: []string{"reference.admin"}}, []string{"reference.read", "reference.admin"})
	if len(visible) != 0 {
		t.Fatalf("menu should honor the user's permissions: %#v", visible)
	}
}
