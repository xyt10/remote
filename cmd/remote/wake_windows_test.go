//go:build windows

package main

import (
	"slices"
	"strings"
	"testing"
)

// The network cards of virtual machines cannot wake them, so these stand in
// for real ones. Every change is printed.
const fakeCards = `
$fake = @(
  @{ Name = 'Ethernet [1]'; InterfaceDescription = "Intel's I225-V"; PnPDeviceID = 'PCI\VEN_1&DEV_1\3&1'; NdisPhysicalMedium = 14 }
  @{ Name = 'Ethernet 2'; InterfaceDescription = 'Realtek, all set'; PnPDeviceID = 'PCI\VEN_1&DEV_1\3&11'; NdisPhysicalMedium = 14 }
  @{ Name = 'WLAN'; InterfaceDescription = 'Wi-Fi without a limit'; PnPDeviceID = 'PCI\WIFI\1'; NdisPhysicalMedium = 9 }
  @{ Name = 'Bluetooth'; InterfaceDescription = 'Bluetooth'; PnPDeviceID = 'BTH\1'; NdisPhysicalMedium = 10 }
  @{ Name = 'Virtual'; InterfaceDescription = '没有这项功能'; PnPDeviceID = 'VMBUS\1'; NdisPhysicalMedium = 0 }
) | ForEach-Object { [pscustomobject]$_ }
$magic = @{ 'Ethernet [1]' = 'START1'; 'Ethernet 2' = 'Enabled'; 'WLAN' = 'Enabled'; 'Virtual' = 'Unsupported' }
$wmi = @{
  MSPower_DeviceWakeEnable = @(
    [pscustomobject]@{ InstanceName = 'PCI\VEN_1&DEV_1\3&11_0'; Enable = $true }
    [pscustomobject]@{ InstanceName = 'pci\ven_1&dev_1\3&1_0'; Enable = START2 }
    [pscustomobject]@{ InstanceName = 'PCI\WIFI\1_0'; Enable = $false })
  MSNdis_DeviceWakeOnMagicPacketOnly = @(
    [pscustomobject]@{ InstanceName = 'PCI\VEN_1&DEV_1\3&11_0'; EnableWakeOnMagicPacketOnly = $true }
    [pscustomobject]@{ InstanceName = 'PCI\VEN_1&DEV_1\3&1_0'; EnableWakeOnMagicPacketOnly = START2 })
}
function Get-NetAdapter { [CmdletBinding()] param([switch]$Physical) $fake }
function Get-NetAdapterPowerManagement { [CmdletBinding()] param($Name)
  $magic.Keys | Where-Object { $_ -like $Name } | ForEach-Object { [pscustomobject]@{ WakeOnMagicPacket = $magic[$_] } } }
function Set-NetAdapterPowerManagement { [CmdletBinding()] param($Name, $WakeOnMagicPacket, [switch]$NoRestart)
  $magic.Keys | Where-Object { $_ -like $Name } | ForEach-Object { [Console]::Error.WriteLine("SET $_ magic $WakeOnMagicPacket") } }
function Get-CimInstance { [CmdletBinding()] param($Namespace, $ClassName) $wmi[$ClassName] }
function Set-CimInstance { [CmdletBinding()] param($InputObject, $Property)
  $Property.Keys | ForEach-Object { [Console]::Error.WriteLine("SET $($InputObject.InstanceName) $_ $($Property[$_])") } }
`

func TestWakeCards(t *testing.T) {
	var changes []string
	stderrOf = func(s string) {
		for _, l := range strings.Split(s, "\n") {
			changes = append(changes, strings.TrimSpace(l))
		}
	}
	defer func() { stderrOf = printStderr }()

	before := strings.NewReplacer("START1", "Disabled", "START2", "$false").Replace(fakeCards)
	cards, err := armCards(before)
	if err != nil {
		t.Fatal(err)
	}
	want := []wakeCard{
		{ID: `PCI\VEN_1&DEV_1\3&1`, Name: "Intel's I225-V", Magic: true, Arm: true, Only: true, Ready: true},
		{ID: `PCI\VEN_1&DEV_1\3&11`, Name: "Realtek, all set", Ready: true},
		{ID: `PCI\WIFI\1`, Name: "Wi-Fi without a limit"},
		{ID: `VMBUS\1`, Name: "没有这项功能"},
	}
	if !slices.Equal(cards, want) {
		t.Errorf("got  %+v\nwant %+v", cards, want)
	}
	if want := []string{
		"SET Ethernet [1] magic Enabled",
		`SET PCI\VEN_1&DEV_1\3&1_0 EnableWakeOnMagicPacketOnly True`,
		`SET pci\ven_1&dev_1\3&1_0 Enable True`,
	}; !slices.Equal(changes, want) {
		t.Errorf("switching on: %q", changes)
	}

	changes = nil
	after := strings.NewReplacer("START1", "Enabled", "START2", "$true").Replace(fakeCards)
	if _, err := disarmCards(after, cards[:1]); err != nil {
		t.Fatal(err)
	}
	if want := []string{
		"SET Ethernet [1] magic Disabled",
		`SET pci\ven_1&dev_1\3&1_0 Enable False`,
		`SET PCI\VEN_1&DEV_1\3&1_0 EnableWakeOnMagicPacketOnly False`,
	}; !slices.Equal(changes, want) {
		t.Errorf("putting back: %q", changes)
	}
}
