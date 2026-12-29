package events

import (
	"testing"
	"time"
)

func TestConfirmClosesWhatItsSourceNoLongerSees(t *testing.T) {
	alert := func(source string, kind Kind, subject string) Event {
		return Event{Source: source, Kind: kind, Severity: SeverityCritical, Subject: subject, Message: "down"}
	}
	probe := ProbeSource("access")
	kinds := []Kind{KindAppUnhealthy, KindSaturationStart}
	b := NewBus(50, time.Now)
	for _, e := range []Event{
		alert(probe, KindAppUnhealthy, "lost-recovery"), alert(probe, KindAppUnhealthy, "lost-recovery"),
		alert(probe, KindAppUnhealthy, "still-down"),
		alert(ProbeSource("http"), KindAppUnhealthy, "other-probe"),
		alert(SourceAgent, KindNodePressureStart, "node"),
	} {
		b.Publish(e)
	}
	before := len(b.Snapshot())
	list := []Event{alert("forged", KindAppUnhealthy, "still-down"), alert("forged", KindAppUnhealthy, "missing"),
		alert("forged", KindAppUnhealthy, "other-probe"), alert("forged", KindInfo, "not an alert")}

	closed, opened := b.Confirm(probe, kinds, list, "no longer seen")
	if closed != 1 || opened != 1 {
		t.Fatalf("closed = %d, opened = %d, want 1 and 1", closed, opened)
	}
	got := b.Snapshot()[before:]
	if got[0].Kind != KindAppUnhealthy || got[0].Subject != "missing" || got[0].Source != probe {
		t.Errorf("opened = %+v", got[0])
	}
	if got[1].Kind != KindAppRecovered || got[1].Subject != "lost-recovery" || got[1].Severity != SeverityInfo {
		t.Errorf("closed = %+v", got[1])
	}
	if closed, opened := b.Confirm(probe, kinds, list, "again"); closed != 0 || opened != 0 {
		t.Errorf("second call: closed = %d, opened = %d, want nothing", closed, opened)
	}
	if closed, _ := b.Confirm(probe, kinds, nil, "all clear"); closed != 2 {
		t.Errorf("empty list closed %d alerts, want the 2 of this probe", closed)
	}
}
