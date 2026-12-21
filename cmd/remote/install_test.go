package main

import (
	"encoding/xml"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestTaskXML(t *testing.T) {
	t.Setenv("USERDOMAIN", "PC")
	t.Setenv("USERNAME", "a&b")
	s := taskXML(`C:\Program Files\remote <x>\remote.exe`, "host", "HighestAvailable")
	body := s[strings.Index(s, "?>")+2:] // the declaration names UTF-16
	var task struct {
		Trigger string `xml:"Triggers>LogonTrigger>UserId"`
		Command string `xml:"Actions>Exec>Command"`
		Args    string `xml:"Actions>Exec>Arguments"`
		Limit   string `xml:"Settings>ExecutionTimeLimit"`
		Battery bool   `xml:"Settings>DisallowStartIfOnBatteries"`
	}
	if err := xml.Unmarshal([]byte(body), &task); err != nil {
		t.Fatal(err)
	}
	if task.Trigger != `PC\a&b` || task.Command != `C:\Program Files\remote <x>\remote.exe` ||
		task.Args != "autostart host" || task.Limit != "PT0S" || task.Battery {
		t.Fatalf("%+v", task)
	}
	b := utf16File("A€")
	if b[0] != 0xFF || b[1] != 0xFE || string(utf16.Decode([]uint16{uint16(b[2]) | uint16(b[3])<<8, uint16(b[4]) | uint16(b[5])<<8})) != "A€" {
		t.Fatalf("%x", b)
	}
}
