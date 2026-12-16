package fleet

import "testing"

func TestSample(t *testing.T) {
	s, err := parse("pc 32 100 200 110 290 100 70 3145728 1048576 72.5 60.1")
	if err != nil || s.Busy != 10 || s.Memory != 30 || s.Disk != 75 || s.Free != 1 || s.IO != 72.5 || s.Minute != 60.1 {
		t.Fatal(s, err)
	}
	if _, err = parse("pc 32 1 1"); err == nil {
		t.Fatal("incomplete telemetry must not report idle")
	}
}
