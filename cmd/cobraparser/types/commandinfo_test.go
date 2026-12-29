package types

import (
	"reflect"
	"testing"
)

// TestParseFlagsFromSection covers flag lines with and without the "[=true|false]" suffix on
// boolean flags. It is a parsing edge case that no cluster test reaches.
func TestParseFlagsFromSection(t *testing.T) {
	const help = `Options:
      --build                        Build images
  -d, --detach                       Detached mode
      --pull string                  Pull image (default "policy")
      --no-build[=true|false]        Do not build images
  -V, --renew[=true|false]           Recreate volumes (default true)
  -t, --timeout int                  Timeout in seconds
`
	expected := []FlagInfo{
		{Name: "build", Type: "bool", Description: "Build images"},
		{Name: "detach", Shorthand: "d", Type: "bool", Description: "Detached mode"},
		{Name: "pull", Type: "string", Description: "Pull image", Default: `"policy"`},
		{Name: "no-build", Type: "bool", Description: "Do not build images"},
		{Name: "renew", Shorthand: "V", Type: "bool", Description: "Recreate volumes", Default: "true"},
		{Name: "timeout", Shorthand: "t", Type: "int", Description: "Timeout in seconds"},
	}
	actual := parseFlagsFromSection(help, false, false, `(?m:^Options:)`)
	if !reflect.DeepEqual(expected, actual) {
		t.Errorf("expected %+v\ngot %+v", expected, actual)
	}
}
