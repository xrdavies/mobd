package service

import (
	"strings"
	"testing"
)

func TestTaskDefinition(t *testing.T) {
	got := renderTask(`C:\Windows\System32\conhost.exe`, `C:\Users\Me Too\mobd.exe`, `C:\Users\Me Too\AppData\Local\mobd\service.json`, `C:\work & play`, `PC\me`, false)
	for _, want := range []string{
		`<Command>C:\Windows\System32\conhost.exe</Command>`,
		`<Arguments>--headless &#34;C:\Users\Me Too\mobd.exe&#34; serve --config &#34;C:\Users\Me Too\AppData\Local\mobd\service.json&#34;</Arguments>`,
		`<WorkingDirectory>C:\work &amp; play</WorkingDirectory>`,
		`<UserId>PC\me</UserId><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel>`,
		`<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`,
		`<RestartOnFailure>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("task lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "LogonTrigger") {
		t.Error("a task without --login has a logon trigger")
	}
	if !strings.Contains(renderTask("c", "e", "s", "w", `PC\me`, true), `<LogonTrigger><Enabled>true</Enabled><UserId>PC\me</UserId></LogonTrigger>`) {
		t.Error("--login adds no logon trigger")
	}
}

func TestWindowsArguments(t *testing.T) {
	for in, want := range map[string]string{
		`C:\mobd.exe`:     `C:\mobd.exe`,
		`C:\a b\mobd.exe`: `"C:\a b\mobd.exe"`,
		`C:\a b\`:         `"C:\a b\\"`,
		`say "hi"`:        `"say \"hi\""`,
		``:                `""`,
	} {
		if got := winArg(in); got != want {
			t.Errorf("winArg(%q) = %s, want %s", in, got, want)
		}
	}
}
