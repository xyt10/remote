package host

import (
	"fmt"
	"strings"
	"unicode"
)

const pinTitle = "Remote 远程桌面"

// pinText is what the PIN window says. The name comes from the other
// device, so it is cut short and stripped of anything but text.
func pinText(name, pin string) string {
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, name)
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40]) + "…"
	}
	return fmt.Sprintf("设备“%s”想要控制这台电脑。\n\n如果是你本人，请在那台设备上输入 PIN：%s\n\n不认识就不用理会，2 分钟后失效。", name, pin)
}
