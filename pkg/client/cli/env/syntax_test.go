package env

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/stretchr/testify/require"
)

func TestSyntax_WriteEntry(t *testing.T) {
	tests := []struct {
		name  string
		e     Syntax
		key   string
		value string
		want  string
	}{
		{
			`sh A=B C`,
			SyntaxSh,
			`A`,
			`B C`,
			`A='B C'`,
		},
		{
			`sh A=B "C"`,
			SyntaxSh,
			`A`,
			`B "C"`,
			`A='B "C"'`,
		},
		{
			`sh A="B C"`,
			SyntaxSh,
			`A`,
			`"B C"`,
			`A='"B C"'`,
		},
		{
			`sh A=B 'C X'`,
			SyntaxSh,
			`A`,
			`B 'C X'`,
			`A='B '\''C X'\'`,
		},
		{
			`compose A=B 'C X'`,
			SyntaxCompose,
			`A`,
			`B 'C X'`,
			`A='B \'C X\''`,
		},
		{
			`compose A=B\nC\t"D"`,
			SyntaxCompose,
			`A`,
			"B\nC\t\"D\"",
			`A="B\nC\t\"D\""`,
		},
		{
			`sh A='B C'`,
			SyntaxSh,
			`A`,
			`'B C'`,
			`A=\''B C'\'`,
		},
		{
			`sh A=\"B\" \"C\"`,
			SyntaxSh,
			`A`,
			`\"B\" \"C\"`,
			`A='\"B\" \"C\"'`,
		},
		{
			`csh A=B C`,
			SyntaxCsh,
			`A`,
			`B C`,
			`set A='B C'`,
		},
		{
			`csh A=B!C`,
			SyntaxCsh,
			`A`,
			`B!C`,
			`set A=B\!C`,
		},
		{
			`csh:export A=B\nC!`,
			SyntaxCshExport,
			`A`,
			"B\nC!",
			"setenv A 'B\\\nC\\!'",
		},
		{
			`csh:export A=B 'C X'`,
			SyntaxCshExport,
			`A`,
			`B 'C X'`,
			`setenv A 'B '\''C X'\'`,
		},
		{
			`ps A=B C`,
			SyntaxPS,
			`A`,
			`B C`,
			`$Env:A='B C'`,
		},
		{
			`ps A='B C'`,
			SyntaxPS,
			`A`,
			`'B C'`,
			`$Env:A='''B C'''`,
		},
		{
			`ps:export A='B C'`,
			SyntaxPSExport,
			`A`,
			`'B C'`,
			`[Environment]::SetEnvironmentVariable('A', '''B C''', 'User')`,
		},
		{
			`ps:export A=B C`,
			SyntaxPSExport,
			`A`,
			`B C`,
			`[Environment]::SetEnvironmentVariable('A', 'B C', 'User')`,
		},
		{
			`ps:export A="B C"`,
			SyntaxPSExport,
			`A`,
			`"B C"`,
			`[Environment]::SetEnvironmentVariable('A', '"B C"', 'User')`,
		},
		{
			`ps my-var=B`,
			SyntaxPS,
			`my-var`,
			`B`,
			`[Environment]::SetEnvironmentVariable('my-var', 'B')`,
		},
		{
			`cmd A=B C`,
			SyntaxCmd,
			`A`,
			`B C`,
			`set A=B C`,
		},
		{
			`cmd A="B&C" 100%`,
			SyntaxCmd,
			`A`,
			`"B&C" 100%`,
			`set A=^"B^&C^" 100%%`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := tt.e.WriteEntry(tt.key, tt.value)
			require.NoError(t, err)
			require.Equal(t, tt.want, r)
		})
	}
}

func TestSyntax_WriteEntry_composeRoundTrip(t *testing.T) {
	values := []string{
		``,
		`plain`,
		`B C`,
		`B 'C X'`,
		`it's`,
		`C:\dir\`,
		`C:\dir\ x`,
		`a\'b`,
		`a\\'b`,
		`\`,
		`\n is not a newline`,
		`$HOME and ${PATH}`,
		`$$`,
		`"double"`,
		"B\nC\t\"D\"",
		"multi\nline $HOME\nC:\\dir\\",
		"line\\nbreak\r\n",
		`# not a comment`,
		`value #comment`,
	}
	for _, v := range values {
		t.Run(v, func(t *testing.T) {
			r, err := SyntaxCompose.WriteEntry("A", v)
			require.NoError(t, err)
			env, err := dotenv.UnmarshalWithLookup(r, func(string) (string, bool) { return "x", true })
			require.NoError(t, err, r)
			require.Equal(t, v, env["A"], r)
		})
	}
}

func TestSyntax_WriteEntry_cshRoundTrip(t *testing.T) {
	values := []string{
		``,
		`plain`,
		`B C`,
		`it's`,
		`!`,
		`B!C`,
		`!!`,
		`a\!b`,
		`$HOME and ${PATH}`,
		"`date`",
		`*?[a]~{b}`,
		`\`,
		`C:\dir\`,
		"multi\nline",
		"two\n\nnewlines\n",
		"backslash\\\nnewline",
		"tab\tcr\r",
		"^x^y",
	}
	shells := 0
	for _, sh := range []string{"tcsh", "csh"} {
		shPath, err := exec.LookPath(sh)
		if err != nil {
			continue
		}
		shells++
		for _, e := range []Syntax{SyntaxCsh, SyntaxCshExport} {
			for _, v := range values {
				t.Run(sh+"/"+syntaxNames[e]+"/"+v, func(t *testing.T) {
					r, err := e.WriteEntry("A", v)
					require.NoError(t, err)
					dir := t.TempDir()
					require.NoError(t, os.WriteFile(filepath.Join(dir, "env.csh"), []byte(r+"\n"), 0o600))
					script := "source env.csh\n"
					if e == SyntaxCsh {
						script += "setenv A $A:q\n"
					}
					script += "printenv A\n"
					require.NoError(t, os.WriteFile(filepath.Join(dir, "run.csh"), []byte(script), 0o600))
					cmd := exec.Command(shPath, "-f", "run.csh")
					cmd.Dir = dir
					out, err := cmd.CombinedOutput()
					require.NoError(t, err, "%s: %s", r, out)
					require.Equal(t, v+"\n", string(out), r)
				})
			}
		}
	}
	if shells == 0 {
		t.Skip("neither tcsh nor csh is installed")
	}
}

// windowsShellsEnv has values and names that need special care in files for cmd or Powershell.
func windowsShellsEnv() map[string]string {
	env := map[string]string{
		`TP_my-var`:  `dash`,
		`TP_my.var`:  `dot`,
		`TP_my[var]`: `brackets`,
	}
	for i, v := range []string{
		`plain`,
		`B C`,
		` spaces `,
		`it's`,
		`"double"`,
		`say "a&b"`,
		`https://host/path?a=1&b=2`,
		`p%40ss`,
		`100%`,
		`%PATH%`,
		`$HOME and ${PATH}`,
		"`date`",
		`a|b`,
		`a<b>c`,
		`a^b^^c`,
		`(a) b!`,
		`C:\dir\`,
	} {
		env[fmt.Sprintf("TP_%d", i)] = v
	}
	return env
}

func TestSyntax_WriteEntry_psRoundTrip(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh is not installed")
	}
	env := windowsShellsEnv()
	env["TP_lines"] = "multi\nline"
	env["TP_typographic"] = "it\u2019s \u2018a\u2018 \u201ab\u201b \u201cc\u201d"

	dir := t.TempDir()
	require.NoError(t, SyntaxPS.writeFile(filepath.Join(dir, "env.ps1"), env))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "run.ps1"), []byte(`. ./env.ps1
[Environment]::GetEnvironmentVariables() | ConvertTo-Json -EscapeHandling EscapeNonAscii
`), 0o600))
	cmd := exec.Command(pwsh, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "run.ps1")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	var got map[string]string
	require.NoError(t, json.Unmarshal(out, &got), "%s", out)
	for k, v := range env {
		require.Equal(t, v, got[k], k)
	}
}

func TestSyntax_WriteEntry_cmdRoundTrip(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("cmd only exists on Windows")
	}
	env := windowsShellsEnv()

	dir := t.TempDir()
	require.NoError(t, SyntaxCmd.writeFile(filepath.Join(dir, "env.cmd"), env))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "run.cmd"), []byte("@echo off\r\ncall env.cmd\r\nset TP_\r\n"), 0o600))
	cmd := exec.Command("cmd", "/c", "run.cmd")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	lines := strings.Split(string(out), "\r\n")
	for k, v := range env {
		require.Contains(t, lines, k+"="+v)
	}
}

func TestFlags_MaybeWrite_stdout(t *testing.T) {
	saveStdout := os.Stdout
	t.Cleanup(func() { os.Stdout = saveStdout })
	stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = stdout.Close() })
	os.Stdout = stdout

	f := Flags{File: "-", Syntax: SyntaxSh, JSON: "-"}
	require.NoError(t, f.MaybeWrite(map[string]string{"A": "B C"}))
	_, err = stdout.WriteString("after\n")
	require.NoError(t, err)
	require.NoError(t, stdout.Close())

	data, err := os.ReadFile(stdout.Name())
	require.NoError(t, err)
	require.Equal(t, "A='B C'\n{\n  \"A\": \"B C\"\n}\nafter\n", string(data))
}

func TestSyntax_WriteToFileAndClose(t *testing.T) {
	for _, e := range []Syntax{SyntaxDocker, SyntaxJSON} {
		t.Run(syntaxNames[e], func(t *testing.T) {
			file, err := os.Create(filepath.Join(t.TempDir(), "env"))
			require.NoError(t, err)
			require.NoError(t, e.WriteToFileAndClose(file, map[string]string{"A": "B"}))
			require.ErrorIs(t, file.Close(), os.ErrClosed)
		})
	}
}
