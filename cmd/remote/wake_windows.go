//go:build windows

package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Waking this computer from afar takes three settings that Windows does not
// always make by itself: the network card must react to magic packets, it
// must be allowed to wake the computer, and "fast startup" must be off, as
// it leaves the card without power after a shutdown. Whatever is changed is
// written down and put back on uninstall.

// wakeSaved is what was changed, in state/wake.json.
type wakeSaved struct {
	Cards []wakeCard `json:"cards"`
	// Fast is the old HiberbootEnabled: nil if it was not changed, -1 if
	// there was none.
	Fast *int64 `json:"fast,omitempty"`
}

// wakeCard is a network card and which of its settings were switched on.
type wakeCard struct {
	ID    string `json:"id"` // its PnP device ID
	Name  string `json:"name"`
	Magic bool   `json:"magic"` // reacts to magic packets
	Arm   bool   `json:"arm"`   // may wake the computer
	Only  bool   `json:"only"`  // by nothing but magic packets
	Ready bool   `json:"ready"` // can wake the computer now
}

const (
	powerKey   = `SYSTEM\CurrentControlSet\Control\Session Manager\Power`
	powerValue = "HiberbootEnabled"

	// $cards are the physical network cards, wired or Wi-Fi, but neither
	// Bluetooth nor mobile. A card that may wake the computer would do so
	// for all kinds of packets, therefore it is limited to magic ones; one
	// that cannot be limited is left alone, unless it is wired.
	wakeScriptHead = `
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding $false
$cards = @(Get-NetAdapter -Physical -ErrorAction SilentlyContinue | Where-Object { $_.PnPDeviceID -and $_.NdisPhysicalMedium -in 0, 9, 14 })
function Setting($class, $id) {
  Get-CimInstance -Namespace root\wmi -ClassName $class -ErrorAction SilentlyContinue |
    Where-Object { $_.InstanceName -and $_.InstanceName.StartsWith($id + '_', 'OrdinalIgnoreCase') } | Select-Object -First 1
}
function Magic($card, $value) {
  $n = [Management.Automation.WildcardPattern]::Escape($card.Name)
  Set-NetAdapterPowerManagement -Name $n -WakeOnMagicPacket $value -NoRestart
}
`
	wakeScriptOn = wakeScriptHead + `
$done = @(foreach ($c in $cards) {
  $r = [ordered]@{ id = $c.PnPDeviceID; name = $c.InterfaceDescription; magic = $false; arm = $false; only = $false; ready = $false }
  try {
    $pm = Get-NetAdapterPowerManagement -Name ([Management.Automation.WildcardPattern]::Escape($c.Name)) -ErrorAction SilentlyContinue
    if ($pm -and "$($pm.WakeOnMagicPacket)" -eq 'Disabled') { Magic $c 'Enabled'; $r.magic = $true }
    $arm = Setting 'MSPower_DeviceWakeEnable' $c.PnPDeviceID
    $only = Setting 'MSNdis_DeviceWakeOnMagicPacketOnly' $c.PnPDeviceID
    if ($arm -and -not $arm.Enable -and ($only -or $c.NdisPhysicalMedium -ne 9)) {
      if ($only -and -not $only.EnableWakeOnMagicPacketOnly) {
        Set-CimInstance -InputObject $only -Property @{ EnableWakeOnMagicPacketOnly = $true }
        $r.only = $true
      }
      Set-CimInstance -InputObject $arm -Property @{ Enable = $true }
      $r.arm = $true
    }
    $r.ready = [bool]($arm -and ($arm.Enable -or $r.arm) -and -not ($pm -and "$($pm.WakeOnMagicPacket)" -eq 'Unsupported'))
  } catch { [Console]::Error.WriteLine("$($c.InterfaceDescription): $_") }
  $r
})
ConvertTo-Json -Compress -InputObject $done
`
	// $saved comes in front.
	wakeScriptOff = wakeScriptHead + `
foreach ($s in $saved) {
  try {
    $c = $cards | Where-Object { $_.PnPDeviceID -eq $s.id } | Select-Object -First 1
    if ($s.magic -and $c) { Magic $c 'Disabled' }
    if ($s.arm) { $x = Setting 'MSPower_DeviceWakeEnable' $s.id; if ($x) { Set-CimInstance -InputObject $x -Property @{ Enable = $false } } }
    if ($s.only) { $x = Setting 'MSNdis_DeviceWakeOnMagicPacketOnly' $s.id; if ($x) { Set-CimInstance -InputObject $x -Property @{ EnableWakeOnMagicPacketOnly = $false } } }
  } catch { [Console]::Error.WriteLine("$($s.name): $_") }
}
`
)

// stderrOf gets what a script has complained about.
var stderrOf = printStderr

func printStderr(s string) { fmt.Println("  ", s) }

func powershell(script string) ([]byte, error) {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	// Anything about progress would turn the error output into XML.
	script = "$ProgressPreference = 'SilentlyContinue'\n" + script
	var b []byte
	for _, c := range utf16.Encode([]rune(script)) {
		b = append(b, byte(c), byte(c>>8))
	}
	cmd := exec.Command(filepath.Join(dir, `WindowsPowerShell\v1.0\powershell.exe`),
		"-NoProfile", "-NonInteractive", "-OutputFormat", "Text", "-ExecutionPolicy", "Bypass", "-EncodedCommand", base64.StdEncoding.EncodeToString(b))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if msg := strings.TrimSpace(stderr.String()); msg != "" && !strings.HasPrefix(msg, "#< CLIXML") {
		stderrOf(msg)
	}
	if err != nil {
		return nil, fmt.Errorf("powershell: %w", err)
	}
	return out, nil
}

func wakeFile(state string) string { return filepath.Join(state, "wake.json") }

func loadWake(state string) (s wakeSaved) {
	if b, err := os.ReadFile(wakeFile(state)); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

// allowWake makes the settings.
func allowWake(state string) error {
	saved := loadWake(state) // of an earlier install: what was before that counts
	save := func() error {
		b, _ := json.Marshal(saved)
		return os.WriteFile(wakeFile(state), b, 0o600)
	}
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, powerKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	old := int64(-1)
	if v, _, err := k.GetIntegerValue(powerValue); err == nil {
		old = int64(v)
	}
	if old != 0 {
		if saved.Fast == nil {
			saved.Fast = &old
		}
		if err := save(); err != nil {
			return err
		}
		if err := k.SetDWordValue(powerValue, 0); err != nil {
			return err
		}
	}

	cards, err := armCards("")
	if err != nil {
		return err
	}
	restart, ready := false, []string{}
	for _, c := range cards {
		restart = restart || c.Magic
		if c.Ready {
			ready = append(ready, c.Name)
		}
		if !c.Magic && !c.Arm && !c.Only {
			continue
		}
		merged := false
		for i := range saved.Cards {
			if o := &saved.Cards[i]; o.ID == c.ID {
				o.Magic, o.Arm, o.Only = o.Magic || c.Magic, o.Arm || c.Arm, o.Only || c.Only
				merged = true
			}
		}
		if !merged {
			saved.Cards = append(saved.Cards, c)
		}
	}
	if err := save(); err != nil {
		return err
	}
	if len(ready) == 0 {
		return errors.New("没有能唤醒这台电脑的网卡（没有这项功能，或者需要装网卡厂商的驱动）")
	}
	fmt.Printf("  ✓ 远程开机：%s 可以唤醒这台电脑；「快速启动」已关闭（它会让关机后的网卡断电）\n", strings.Join(ready, "、"))
	if restart {
		fmt.Println("    网卡的设置在重启一次 Windows 之后生效。")
	}
	fmt.Println("    要在关机后也能唤醒，主板 BIOS 里的网络唤醒（Wake on LAN / PCI-E 唤醒）也要打开，这一项程序改不了。")
	return nil
}

// armCards lets the network cards wake the computer. prelude goes in front
// of the script.
func armCards(prelude string) ([]wakeCard, error) {
	out, err := powershell(prelude + wakeScriptOn)
	if err != nil {
		return nil, err
	}
	var cards []wakeCard
	if err := json.Unmarshal(out, &cards); err != nil {
		return nil, fmt.Errorf("powershell: %w: %.200s", err, out)
	}
	return cards, nil
}

// disarmCards undoes what armCards has done.
func disarmCards(prelude string, cards []wakeCard) ([]byte, error) {
	b, _ := json.Marshal(cards)
	// Assigned first: this PowerShell hands an array on as one piece.
	return powershell(prelude + "$saved = ConvertFrom-Json '" + strings.ReplaceAll(string(b), "'", "''") + "'\n" + wakeScriptOff)
}

// restoreWake puts back what allowWake has changed.
func restoreWake(state string) {
	saved := loadWake(state)
	if saved.Fast != nil {
		if k, err := registry.OpenKey(registry.LOCAL_MACHINE, powerKey, registry.SET_VALUE); err == nil {
			if *saved.Fast < 0 {
				k.DeleteValue(powerValue)
			} else {
				k.SetDWordValue(powerValue, uint32(*saved.Fast))
			}
			k.Close()
		}
	}
	if len(saved.Cards) > 0 {
		if _, err := disarmCards("", saved.Cards); err != nil {
			fmt.Println("  ✗ 没能还原网卡的唤醒设置:", err)
			return
		}
	}
	os.Remove(wakeFile(state))
}
