package sysd

import (
	"fmt"
	stdio "mhetzi/btrfsBackup/StdIo"

	"github.com/godbus/dbus/v5"
)

type SystemdStartMode string
type SystemdStopMode string
type SystemdRestoreMode string

const (
	SystemdStartModeAfter  SystemdStartMode = "after"
	SystemdStartModeBefore SystemdStartMode = "before"
	SystemdStartModeNever  SystemdStartMode = "never"

	SystemdStopModeAfter  SystemdStopMode = "after"
	SystemdStopModeBefore SystemdStopMode = "before"
	SystemdStopModeNever  SystemdStopMode = "never"

	SystemdRestoreModeAfter SystemdRestoreMode = "after"
	SystemdRestoreModeNever SystemdRestoreMode = "never"
)

type SystemdUnitConfig struct {
	Unit        string             `yaml:"unit"`
	StartMode   SystemdStartMode   `yaml:"start_mode"`
	StopMode    SystemdStopMode    `yaml:"stop_mode"`
	RestoreMode SystemdRestoreMode `yaml:"restore_mode"`
	obj         dbus.BusObject     `yaml:"-"`
	currAction  func(string) bool  `yaml:"-"`
	wasRunning  bool               `yaml:"-"`
}

type SystemdUnits struct {
	conn  *dbus.Conn
	obj   dbus.BusObject
	units map[string]SystemdUnitConfig
}

func SystemdGetUnit(conn *dbus.Conn, obj dbus.BusObject, unitName string) (dbus.BusObject, error) {
	var unitPath dbus.ObjectPath
	err := obj.Call("org.freedesktop.systemd1.Manager.GetUnit", 0, unitName).Store(&unitPath)
	if err != nil {
		return nil, err
	}
	unitObj := conn.Object("org.freedesktop.systemd1", unitPath)
	return unitObj, nil
}

func SystemdLoadUnit(obj dbus.BusObject, unitName string) (dbus.ObjectPath, error) {
	var unitPath dbus.ObjectPath
	err := obj.Call("org.freedesktop.systemd1.Manager.LoadUnit", 0, unitName).Store(&unitPath)
	if err != nil {
		return "", err
	}
	return unitPath, nil
}

func NewSystemdUnits(configs []SystemdUnitConfig, currAction func(string) bool) (units *SystemdUnits, err error) {
	err = nil
	units = nil

	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	obj := conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1")
	units = &SystemdUnits{
		conn:  conn,
		obj:   obj,
		units: make(map[string]SystemdUnitConfig),
	}

	for _, unitConfig := range configs {
		unitConfig.currAction = currAction
		units.units[unitConfig.Unit] = unitConfig
	}

	for name, unitConfig := range units.units {
		unitObj, err := SystemdGetUnit(conn, obj, unitConfig.Unit)
		if err != nil {
			if loadPath, loadErr := SystemdLoadUnit(obj, unitConfig.Unit); loadErr == nil {
				unitObj = conn.Object("org.freedesktop.systemd1", loadPath)
			} else {
				return nil, err
			}
		}
		unitConfig.obj = unitObj
		units.units[name] = unitConfig
	}

	return
}

func (unit *SystemdUnitConfig) Start() error {
	stdio.OutPrintfl("Starting Unit %s...", unit.Unit)
	if unit.obj == nil {
		return fmt.Errorf("Unit %s has no object", unit.Unit)
	}
	if unit.currAction != nil {
		unit.currAction(fmt.Sprintf("Starting Unit %s...", unit.Unit))
	}
	return unit.obj.Call("org.freedesktop.systemd1.Unit.Start", 0, "replace").Err
}

func (unit *SystemdUnitConfig) Stop() error {
	stdio.OutPrintfl("Stopping Unit %s...", unit.Unit)
	if unit.obj == nil {
		return fmt.Errorf("Unit %s has no object", unit.Unit)
	}

	if unit.currAction != nil {
		unit.currAction(fmt.Sprintf("Stopping Unit %s...", unit.Unit))
	}
	return unit.obj.Call("org.freedesktop.systemd1.Unit.Stop", 0, "replace").Err
}

func (unit *SystemdUnitConfig) Restart() error {
	stdio.OutPrintfl("Restarting Unit %s...", unit.Unit)
	if unit.obj == nil {
		return fmt.Errorf("Unit %s has no object", unit.Unit)
	}
	if unit.currAction != nil {
		unit.currAction(fmt.Sprintf("Restarting Unit %s...", unit.Unit))
	}
	return unit.obj.Call("org.freedesktop.systemd1.Unit.Restart", 0, "replace").Err
}

func (unit *SystemdUnitConfig) GetSubState(unitName string) (string, error) {
	if unit.obj == nil {
		return "", fmt.Errorf("Unit %s has no object", unit.Unit)
	}
	var subState string
	err := unit.obj.Call("org.freedesktop.DBus.Properties.Get", 0, "org.freedesktop.systemd1.Unit", "SubState").Store(&subState)
	if err != nil {
		return "", err
	}
	return subState, nil
}

func (unit *SystemdUnitConfig) StartingBackup() error {
	curr_state, err := unit.GetSubState(unit.Unit)
	if err != nil {
		return fmt.Errorf("Error getting substate for unit %s: %w", unit.Unit, err)
	}
	unit.wasRunning = (curr_state == "running")

	if unit.StartMode == SystemdStartModeBefore {
		if err := unit.Start(); err != nil {
			return err
		}
	}
	if unit.StopMode == SystemdStopModeBefore {
		return unit.Stop()
	} else if unit.StopMode == SystemdStopModeAfter {
		return nil
	} else if unit.StartMode == SystemdStartModeAfter {
		return nil
	} else if unit.StartMode == SystemdStartModeNever || unit.StopMode == SystemdStopModeNever {
		return nil
	} else {
		return fmt.Errorf("Unknown start mode: %s", unit.StartMode)
	}
}

func (unit *SystemdUnitConfig) FinishedBackup() error {
	if unit.StopMode == SystemdStopModeAfter {
		if err := unit.Stop(); err != nil {
			return err
		}
	}
	if unit.StartMode == SystemdStartModeAfter {
		return unit.Start()
	}

	if unit.wasRunning && unit.RestoreMode == SystemdRestoreModeAfter {
		return unit.Start()
	}

	if unit.StartMode == SystemdStartModeBefore || unit.StartMode == SystemdStartModeNever ||
		unit.StopMode == SystemdStopModeBefore || unit.StopMode == SystemdStopModeNever {
		return nil
	}
	return fmt.Errorf("Unknown stop mode: %s", unit.StopMode)
}

func (units *SystemdUnits) StartingBackup() error {
	for _, unit := range units.units {
		if err := unit.StartingBackup(); err != nil {
			return fmt.Errorf("Error starting backup for unit %s: %w", unit.Unit, err)
		}
	}
	return nil
}

func (units *SystemdUnits) FinishedBackup() error {
	for _, unit := range units.units {
		stdio.OutPrintfl("Finishing backup for unit %s, StopMode: %s, StartMode: %s", unit.Unit, unit.StopMode, unit.StartMode)
		if err := unit.FinishedBackup(); err != nil {
			return fmt.Errorf("Error finishing backup for unit %s: %w", unit.Unit, err)
		}
	}
	return nil
}
