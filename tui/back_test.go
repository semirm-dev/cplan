package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"cplan/flow"
)

func TestShiftTabOnFirstFieldGoesBack(t *testing.T) {
	f := newWizard(flow.Providers[0]).environments()
	renderAt(f, 120)
	back := false
	filter := backOnFirst(f, &back)
	shiftTab := tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}

	f.NextField()
	if msg := filter(nil, shiftTab); back || msg != tea.Msg(shiftTab) {
		t.Errorf("shift+tab on the second field: back=%v msg=%#v, want it passed through", back, msg)
	}

	f.PrevField()
	if _, quit := filter(nil, shiftTab).(tea.QuitMsg); !back || !quit {
		t.Errorf("shift+tab on the first field: back=%v quit=%v", back, quit)
	}
}
