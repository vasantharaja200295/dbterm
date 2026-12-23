package main

import (
	"syscall"

	tea "charm.land/bubbletea/v2"
)

var asyncKeyState = syscall.NewLazyDLL("user32.dll").NewProc("GetAsyncKeyState")

// filter removes the ctrl+space that the user did not press. In a Windows
// console, Bubble Tea 2.4.1 reports each press of ctrl, alt or shift alone as
// ctrl+space, because Windows sends a zero character for them. So ask Windows
// if the space bar is down.
func filter(_ tea.Model, msg tea.Msg) tea.Msg {
	if k, ok := msg.(tea.KeyPressMsg); ok && k.String() == "ctrl+space" {
		const space, down = 0x20, 0x8000
		if state, _, _ := asyncKeyState.Call(space); state&down == 0 {
			return nil
		}
	}
	return msg
}
