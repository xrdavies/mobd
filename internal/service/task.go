package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
)

// renderTask writes the Windows Task Scheduler definition of the logon task (docs/windows.md,
// "Process and session model"): it runs as user, only while they are logged in (so mobd is in their
// desktop session), without a window (conhost --headless), with no time limit, restarted after a
// failure; login adds the logon trigger. serve writes mobd.log itself (servicelog_windows.go).
func renderTask(conhost, exe, cfg, workdir, user string, login bool) string {
	escape := func(s string) string { var b bytes.Buffer; _ = xml.EscapeText(&b, []byte(s)); return b.String() }
	triggers := ""
	if login {
		triggers = fmt.Sprintf("  <Triggers>\n    <LogonTrigger><Enabled>true</Enabled><UserId>%s</UserId></LogonTrigger>\n  </Triggers>\n", escape(user))
	}
	args := strings.Join([]string{"--headless", winArg(exe), "serve", "--config", winArg(cfg)}, " ")
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.3" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>mobd office agent daemon</Description></RegistrationInfo>
%s  <Principals>
    <Principal id="Author"><UserId>%s</UserId><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>5</Priority>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec><Command>%s</Command><Arguments>%s</Arguments><WorkingDirectory>%s</WorkingDirectory></Exec>
  </Actions>
</Task>
`, triggers, escape(user), escape(conhost), escape(args), escape(workdir))
}

// winArg quotes one argument for a Windows command line, as CommandLineToArgvW reads it.
func winArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, c := range s {
		switch c {
		case '\\':
			slashes++
			continue
		case '"':
			b.WriteString(strings.Repeat(`\`, 2*slashes+1))
		default:
			b.WriteString(strings.Repeat(`\`, slashes))
		}
		slashes = 0
		b.WriteRune(c)
	}
	b.WriteString(strings.Repeat(`\`, 2*slashes))
	b.WriteByte('"')
	return b.String()
}
