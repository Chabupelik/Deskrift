package config

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	autostartTaskName         = "Deskrift"
	legacyRunRegKeyPath       = `Software\Microsoft\Windows\CurrentVersion\Run`
	legacyStartupApprovedPath = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
	legacyRunValueName        = "Deskrift"
)

var (
	shell32            = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteEx = shell32.NewProc("ShellExecuteExW")
)

type shellExecuteInfo struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIcon        uintptr
	hProcess     windows.Handle
}

type parsedTaskXML struct {
	Settings struct {
		Enabled            *bool  `xml:"Enabled"`
		ExecutionTimeLimit string `xml:"ExecutionTimeLimit"`
	} `xml:"Settings"`
	Triggers struct {
		LogonTrigger []struct {
			Enabled *bool `xml:"Enabled"`
		} `xml:"LogonTrigger"`
	} `xml:"Triggers"`
	Actions struct {
		Exec []struct {
			Command          string `xml:"Command"`
			Arguments        string `xml:"Arguments"`
			WorkingDirectory string `xml:"WorkingDirectory"`
		} `xml:"Exec"`
	} `xml:"Actions"`
}

// IsElevated reports whether the current process is running with elevated admin privileges.
func IsElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

func resolveCurrentExecutable() (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	return filepath.Clean(exePath), nil
}

func isTempBuildExecutable(exePath string) bool {
	lower := strings.ToLower(filepath.Clean(exePath))
	return strings.Contains(lower, `\go-build`)
}

func currentUserID() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	if u.Uid != "" {
		return u.Uid
	}
	return u.Username
}

func escapeXMLText(s string) (string, error) {
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func buildTaskXML(exePath, workDir, userID string) (string, error) {
	escExe, err := escapeXMLText(exePath)
	if err != nil {
		return "", err
	}
	escWorkDir, err := escapeXMLText(workDir)
	if err != nil {
		return "", err
	}
	escUser, err := escapeXMLText(userID)
	if err != nil {
		return "", err
	}

	userElem := ""
	triggerUserElem := ""
	if escUser != "" {
		userElem = fmt.Sprintf("      <UserId>%s</UserId>\r\n", escUser)
		triggerUserElem = fmt.Sprintf("      <UserId>%s</UserId>\r\n", escUser)
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>`+"\r\n"+
		`<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">`+"\r\n"+
		`  <Principals>`+"\r\n"+
		`    <Principal id="Author">`+"\r\n"+
		userElem+
		`      <LogonType>InteractiveToken</LogonType>`+"\r\n"+
		`      <RunLevel>HighestAvailable</RunLevel>`+"\r\n"+
		`    </Principal>`+"\r\n"+
		`  </Principals>`+"\r\n"+
		`  <Settings>`+"\r\n"+
		`    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>`+"\r\n"+
		`    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>`+"\r\n"+
		`    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>`+"\r\n"+
		`    <AllowHardTerminate>true</AllowHardTerminate>`+"\r\n"+
		`    <StartWhenAvailable>true</StartWhenAvailable>`+"\r\n"+
		`    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>`+"\r\n"+
		`    <IdleSettings>`+"\r\n"+
		`      <StopOnIdleEnd>false</StopOnIdleEnd>`+"\r\n"+
		`      <RestartOnIdle>false</RestartOnIdle>`+"\r\n"+
		`    </IdleSettings>`+"\r\n"+
		`    <AllowStartOnDemand>true</AllowStartOnDemand>`+"\r\n"+
		`    <Enabled>true</Enabled>`+"\r\n"+
		`    <Hidden>false</Hidden>`+"\r\n"+
		`    <RunOnlyIfIdle>false</RunOnlyIfIdle>`+"\r\n"+
		`    <WakeToRun>false</WakeToRun>`+"\r\n"+
		`    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`+"\r\n"+
		`    <Priority>7</Priority>`+"\r\n"+
		`    <RestartOnFailure>`+"\r\n"+
		`      <Interval>PT1M</Interval>`+"\r\n"+
		`      <Count>3</Count>`+"\r\n"+
		`    </RestartOnFailure>`+"\r\n"+
		`  </Settings>`+"\r\n"+
		`  <Triggers>`+"\r\n"+
		`    <LogonTrigger>`+"\r\n"+
		`      <Enabled>true</Enabled>`+"\r\n"+
		triggerUserElem+
		`    </LogonTrigger>`+"\r\n"+
		`  </Triggers>`+"\r\n"+
		`  <Actions Context="Author">`+"\r\n"+
		`    <Exec>`+"\r\n"+
		`      <Command>%s</Command>`+"\r\n"+
		`      <Arguments>--tray</Arguments>`+"\r\n"+
		`      <WorkingDirectory>%s</WorkingDirectory>`+"\r\n"+
		`    </Exec>`+"\r\n"+
		`  </Actions>`+"\r\n"+
		`</Task>`+"\r\n", escExe, escWorkDir), nil
}

func encodeUTF16LEWithBOM(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, 2+len(u16)*2)
	out[0] = 0xFF
	out[1] = 0xFE
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(out[2+i*2:], v)
	}
	return out
}

func decodeXMLToUTF8(raw []byte) []byte {
	// Convert UTF-16LE/BE output from schtasks /Query /XML into UTF-8 so encoding/xml can parse it.
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		u16 := make([]uint16, (len(raw)-2)/2)
		for i := range u16 {
			u16[i] = binary.LittleEndian.Uint16(raw[2+i*2:])
		}
		raw = []byte(string(utf16.Decode(u16)))
	} else if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		u16 := make([]uint16, (len(raw)-2)/2)
		for i := range u16 {
			u16[i] = binary.BigEndian.Uint16(raw[2+i*2:])
		}
		raw = []byte(string(utf16.Decode(u16)))
	} else if bytes.Contains(raw[:min(len(raw), 64)], []byte{0x00}) {
		u16 := make([]uint16, len(raw)/2)
		for i := range u16 {
			u16[i] = binary.LittleEndian.Uint16(raw[i*2:])
		}
		raw = []byte(string(utf16.Decode(u16)))
	}
	return raw
}

func parseTaskXML(raw []byte) (*parsedTaskXML, error) {
	utf8Data := decodeXMLToUTF8(raw)
	dec := xml.NewDecoder(bytes.NewReader(utf8Data))
	dec.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		// Content has already been decoded to UTF-8 above.
		return input, nil
	}
	var parsed parsedTaskXML
	if err := dec.Decode(&parsed); err != nil {
		return nil, err
	}
	return &parsed, nil
}

func isTaskXMLActive(parsed *parsedTaskXML) bool {
	if parsed == nil {
		return false
	}
	if parsed.Settings.Enabled != nil && !*parsed.Settings.Enabled {
		return false
	}
	if len(parsed.Triggers.LogonTrigger) == 0 {
		return false
	}
	for _, trig := range parsed.Triggers.LogonTrigger {
		if trig.Enabled == nil || *trig.Enabled {
			return true
		}
	}
	return false
}

func taskMatchesExe(parsed *parsedTaskXML, exePath, workDir string) bool {
	if parsed == nil || len(parsed.Actions.Exec) == 0 {
		return false
	}
	execAction := parsed.Actions.Exec[0]
	cmd := strings.Trim(strings.TrimSpace(execAction.Command), `"`)
	wd := strings.Trim(strings.TrimSpace(execAction.WorkingDirectory), `"`)
	return strings.EqualFold(filepath.Clean(cmd), filepath.Clean(exePath)) &&
		strings.EqualFold(filepath.Clean(wd), filepath.Clean(workDir)) &&
		strings.TrimSpace(execAction.Arguments) == "--tray" &&
		strings.EqualFold(strings.TrimSpace(parsed.Settings.ExecutionTimeLimit), "PT0S")
}

func runSchtasksHidden(args ...string) ([]byte, error) {
	cmd := exec.Command("schtasks.exe", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	return cmd.CombinedOutput()
}

func runSchtasksElevated(args ...string) error {
	const seeMaskNoCloseProcess = 0x00000040
	verbPtr, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString("schtasks.exe")
	if err != nil {
		return err
	}
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = windows.EscapeArg(arg)
	}
	paramsPtr, err := syscall.UTF16PtrFromString(strings.Join(quoted, " "))
	if err != nil {
		return err
	}

	sei := shellExecuteInfo{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfo{})),
		fMask:        seeMaskNoCloseProcess,
		lpVerb:       verbPtr,
		lpFile:       filePtr,
		lpParameters: paramsPtr,
		nShow:        windows.SW_HIDE,
	}
	ret, _, callErr := procShellExecuteEx.Call(uintptr(unsafe.Pointer(&sei)))
	if ret == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return callErr
		}
		return errors.New("ShellExecuteExW failed")
	}
	if sei.hProcess == 0 {
		return nil
	}
	defer windows.CloseHandle(sei.hProcess)

	if _, err := windows.WaitForSingleObject(sei.hProcess, windows.INFINITE); err != nil {
		return err
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(sei.hProcess, &exitCode); err != nil {
		return err
	}
	if exitCode != 0 {
		return fmt.Errorf("schtasks exited with code %d", exitCode)
	}
	return nil
}

func runSchtasksMutate(args ...string) error {
	out, err := runSchtasksHidden(args...)
	if err == nil {
		return nil
	}
	if !IsElevated() {
		if elevErr := runSchtasksElevated(args...); elevErr == nil {
			return nil
		} else {
			return elevErr
		}
	}
	msg := strings.TrimSpace(string(out))
	if msg != "" {
		return fmt.Errorf("%w: %s", err, msg)
	}
	return err
}

func queryAutostartTask() (*parsedTaskXML, bool) {
	out, err := runSchtasksHidden("/Query", "/TN", autostartTaskName, "/XML")
	if err != nil {
		return nil, false
	}
	parsed, parseErr := parseTaskXML(out)
	if parseErr != nil {
		return nil, false
	}
	return parsed, true
}

func hasLegacyRunAutostart() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, legacyRunRegKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()

	val, _, err := k.GetStringValue(legacyRunValueName)
	if err != nil || strings.TrimSpace(val) == "" {
		return false
	}

	// Check Task Manager StartupApproved state: byte[0] == 0x03 (or odd) means disabled.
	ak, err := registry.OpenKey(registry.CURRENT_USER, legacyStartupApprovedPath, registry.QUERY_VALUE)
	if err == nil {
		defer ak.Close()
		raw, _, regErr := ak.GetBinaryValue(legacyRunValueName)
		if regErr == nil && len(raw) > 0 && raw[0] != 0x02 {
			return false
		}
	}
	return true
}

func cleanupLegacyRunAutostart() {
	if k, err := registry.OpenKey(
		registry.CURRENT_USER,
		legacyRunRegKeyPath,
		registry.SET_VALUE|registry.QUERY_VALUE,
	); err == nil {
		_ = k.DeleteValue(legacyRunValueName)
		_ = k.Close()
	}

	if ak, err := registry.OpenKey(
		registry.CURRENT_USER,
		legacyStartupApprovedPath,
		registry.SET_VALUE|registry.QUERY_VALUE,
	); err == nil {
		_ = ak.DeleteValue(legacyRunValueName)
		_ = ak.Close()
	}
}

// SetAutostart registers or removes the elevated Windows Task Scheduler logon task
// and cleans up legacy HKCU\...\Run entries.
func SetAutostart(enable bool) error {
	if enable {
		exePath, err := resolveCurrentExecutable()
		if err != nil {
			return err
		}
		workDir := filepath.Dir(exePath)
		xmlStr, err := buildTaskXML(exePath, workDir, currentUserID())
		if err != nil {
			return err
		}

		tmpFile, err := os.CreateTemp("", "deskrift-task-*.xml")
		if err != nil {
			return err
		}
		tmpPath := tmpFile.Name()
		defer os.Remove(tmpPath)

		if _, err := tmpFile.Write(encodeUTF16LEWithBOM(xmlStr)); err != nil {
			_ = tmpFile.Close()
			return err
		}
		if err := tmpFile.Close(); err != nil {
			return err
		}

		if err := runSchtasksMutate("/Create", "/TN", autostartTaskName, "/XML", tmpPath, "/F"); err != nil {
			return err
		}
		cleanupLegacyRunAutostart()
		return nil
	}

	if _, exists := queryAutostartTask(); exists {
		if err := runSchtasksMutate("/Delete", "/TN", autostartTaskName, "/F"); err != nil {
			return err
		}
	}
	cleanupLegacyRunAutostart()
	return nil
}

// IsAutostartEnabled reports whether the Deskrift scheduled logon task exists and is enabled.
func IsAutostartEnabled() bool {
	parsed, ok := queryAutostartTask()
	if !ok {
		return false
	}
	return isTaskXMLActive(parsed)
}

// IsAutostartSyncedForCurrentExe reports whether autostart is enabled and points to the current executable.
func IsAutostartSyncedForCurrentExe() bool {
	parsed, ok := queryAutostartTask()
	if !ok || !isTaskXMLActive(parsed) {
		return false
	}
	exePath, err := resolveCurrentExecutable()
	if err != nil {
		return false
	}
	return taskMatchesExe(parsed, exePath, filepath.Dir(exePath))
}

// EnsureAutostartSynced silently migrates legacy HKCU\...\Run autostart or repairs stale task paths
// when running with elevated privileges (skipping temporary go-build binaries).
func EnsureAutostartSynced() (bool, error) {
	if !IsElevated() {
		return false, nil
	}
	exePath, err := resolveCurrentExecutable()
	if err != nil || isTempBuildExecutable(exePath) {
		return false, nil
	}
	workDir := filepath.Dir(exePath)

	parsed, exists := queryAutostartTask()
	if !exists {
		if hasLegacyRunAutostart() {
			if err := SetAutostart(true); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, nil
	}

	if hasLegacyRunAutostart() {
		cleanupLegacyRunAutostart()
	}

	if isTaskXMLActive(parsed) && !taskMatchesExe(parsed, exePath, workDir) {
		if err := SetAutostart(true); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}
