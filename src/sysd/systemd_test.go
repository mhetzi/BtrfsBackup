package sysd

import (
	"testing"
)

func TestFinishedBackupStartsUnitStoppedBeforeBackup(t *testing.T) {
	unit := SystemdUnitConfig{
		Unit:      "beesd@6e41f25d-65b1-4a08-9f96-4ba5843c6067.timer",
		StopMode:  SystemdStopModeBefore,
		StartMode: SystemdStartModeAfter,
	}

	err := unit.FinishedBackup()
	if err == nil || err.Error() != "Unit "+unit.Unit+" has no object" {
		t.Fatalf("FinishedBackup() error = %v, want Start() to be called", err)
	}
}
