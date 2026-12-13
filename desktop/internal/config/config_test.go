package config

import (
	"strings"
	"testing"
)

func TestBuildTaskXMLAndParseUTF16RoundTrip(t *testing.T) {
	exePath := `C:\Program Files\Deskrift & Tools\deskrift.exe`
	workDir := `C:\Program Files\Deskrift & Tools`
	userSID := `S-1-5-21-100-200-300-1003`

	xmlStr, err := buildTaskXML(exePath, workDir, userSID)
	if err != nil {
		t.Fatalf("buildTaskXML failed: %v", err)
	}

	required := []string{
		`<RunLevel>HighestAvailable</RunLevel>`,
		`<LogonType>InteractiveToken</LogonType>`,
		`<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`,
		`<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>`,
		`<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>`,
		`<Arguments>--tray</Arguments>`,
		`Deskrift &amp; Tools`,
	}
	for _, needle := range required {
		if !strings.Contains(xmlStr, needle) {
			t.Fatalf("expected %q in generated XML:\n%s", needle, xmlStr)
		}
	}

	utf16Bytes := encodeUTF16LEWithBOM(xmlStr)
	parsed, err := parseTaskXML(utf16Bytes)
	if err != nil {
		t.Fatalf("parseTaskXML(UTF-16LE) failed: %v", err)
	}
	if !isTaskXMLActive(parsed) {
		t.Fatalf("expected generated task XML to be active")
	}
	if !taskMatchesExe(parsed, exePath, workDir) {
		t.Fatalf("expected generated task XML to match exePath & workDir")
	}
	if taskMatchesExe(parsed, `C:\Other\deskrift.exe`, `C:\Other`) {
		t.Fatalf("expected taskMatchesExe to reject different path")
	}
}

func TestIsTaskXMLActiveHandlesDisabledStates(t *testing.T) {
	disabledSettings := `<?xml version="1.0" encoding="UTF-8"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Settings><Enabled>false</Enabled></Settings>
  <Triggers><LogonTrigger><Enabled>true</Enabled></LogonTrigger></Triggers>
</Task>`
	parsed, err := parseTaskXML([]byte(disabledSettings))
	if err != nil {
		t.Fatalf("parseTaskXML failed: %v", err)
	}
	if isTaskXMLActive(parsed) {
		t.Fatalf("expected task with Settings.Enabled=false to be inactive")
	}

	disabledTrigger := `<?xml version="1.0" encoding="UTF-8"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Settings><Enabled>true</Enabled></Settings>
  <Triggers><LogonTrigger><Enabled>false</Enabled></LogonTrigger></Triggers>
</Task>`
	parsed2, err := parseTaskXML([]byte(disabledTrigger))
	if err != nil {
		t.Fatalf("parseTaskXML failed: %v", err)
	}
	if isTaskXMLActive(parsed2) {
		t.Fatalf("expected task with disabled LogonTrigger to be inactive")
	}

	noTrigger := `<?xml version="1.0" encoding="UTF-8"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <Settings><Enabled>true</Enabled></Settings>
  <Triggers />
</Task>`
	parsed3, err := parseTaskXML([]byte(noTrigger))
	if err != nil {
		t.Fatalf("parseTaskXML failed: %v", err)
	}
	if isTaskXMLActive(parsed3) {
		t.Fatalf("expected task without triggers to be inactive")
	}
}
