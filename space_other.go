//go:build !windows

package main

import tea "charm.land/bubbletea/v2"

func filter(_ tea.Model, msg tea.Msg) tea.Msg { return msg }
