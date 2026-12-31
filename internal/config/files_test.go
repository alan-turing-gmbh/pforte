package config

import (
	"path/filepath"
	"reflect"
	"regexp"
	"testing"

	"github.com/alan-turing-gmbh/pforte/examples"
)

// The example and the configurations of machines kept in deploy/ must stay
// valid.
func TestShippedFilesParse(t *testing.T) {
	paths, err := filepath.Glob("../../deploy/*/pforte.toml")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range append(paths, "../../examples/pforte.toml") {
		c, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range c.Models {
			if m.Upstream == "" || m.Slots < 1 {
				t.Fatalf("%s: %+v", path, m)
			}
		}
	}
}

// The example says that it shows every setting: some are commented out, and
// those must be right too.
func TestExampleShowsEverySetting(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[Config](), reflect.TypeFor[Memory](), reflect.TypeFor[Model]()} {
		for i := range typ.NumField() {
			key := typ.Field(i).Tag.Get("toml")
			if key == "-" {
				continue
			}
			if !regexp.MustCompile(`(?m)^(# )?` + key + ` = |^\[+` + key + `\]`).MatchString(examples.Config) {
				t.Errorf("examples/pforte.toml does not show %s", key)
			}
		}
	}
	all := regexp.MustCompile(`(?m)^# ([a-z_]+ = )`).ReplaceAllString(examples.Config, "$1")
	c, err := Parse(all)
	if err != nil {
		t.Fatalf("with every setting switched on: %v", err)
	}
	if c.MaxBodyMB != 50 || c.Memory.Card != "card0" || len(c.Models[0].Env) != 1 {
		t.Fatalf("the settings in comments were not read: %+v", c)
	}
}
