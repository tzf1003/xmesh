package saasdaemon

import (
	"context"
	"errors"
	"fmt"
	"runtime"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
)

// Keep one COM apartment in flight even if the OS stops responding.
// Every dispatch checks the original deadline before the next side effect.
var schedulerSlot = make(chan struct{}, 1)

func runWindowsTask(ctx context.Context, s service, op operation) (taskInfo, error) {
	return runWithScheduler(ctx, s, func(f *windowsFolder) (taskInfo, error) { return s.applyTask(f, op) })
}

func runWithScheduler[T any](ctx context.Context, s service, action func(*windowsFolder) (T, error)) (T, error) {
	var zero T
	select {
	case schedulerSlot <- struct{}{}:
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	type result struct {
		t   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-schedulerSlot }()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		v, err := withScheduler(ctx, s, action)
		done <- result{v, err}
	}()
	select {
	case v := <-done:
		return v.t, v.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

func withScheduler[T any](ctx context.Context, s service, action func(*windowsFolder) (T, error)) (T, error) {
	var zero T
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	// go-ole also returns S_FALSE when this thread already uses the MTA.
	if err != nil && !hasHRESULT(err, 1) {
		return zero, schedulerError("CoInitializeEx", err)
	}
	defer ole.CoUninitialize()
	object, err := oleutil.CreateObject("Schedule.Service")
	if err != nil {
		return zero, schedulerError("CreateObject", err)
	}
	defer object.Release()
	api, err := object.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return zero, schedulerError("QueryInterface", err)
	}
	defer api.Release()
	f := &windowsFolder{ctx: ctx, service: s}
	defer f.clear()
	if _, err = f.invoke(api, ole.DISPATCH_METHOD, "Connect"); err != nil {
		return zero, err
	}
	v, err := f.invoke(api, ole.DISPATCH_METHOD, "GetFolder", `\`)
	if err != nil {
		return zero, err
	}
	f.folder = v.ToIDispatch()
	return action(f)
}

func schedulerError(step string, err error) error {
	var oe *ole.OleError
	if !errors.As(err, &oe) {
		return errService
	}
	code := uint32(oe.Code())
	if ex, ok := oe.SubError().(ole.EXCEPINFO); ok && code == 0x80020009 && ex.SCODE() != 0 {
		code = ex.SCODE()
	}
	// Only the method name and HRESULT may cross the local diagnostic boundary.
	return fmt.Errorf("%w (%s 0x%08x)", errService, step, code)
}

func hasHRESULT(err error, code uint32) bool {
	var oe *ole.OleError
	if !errors.As(err, &oe) {
		return false
	}
	if uint32(oe.Code()) == code {
		return true
	}
	// IDispatch can wrap the scheduler's result in DISP_E_EXCEPTION.
	ex, ok := oe.SubError().(ole.EXCEPINFO)
	return ok && uint32(oe.Code()) == 0x80020009 && ex.SCODE() == code
}

type windowsFolder struct {
	ctx context.Context
	service
	folder, registered *ole.IDispatch
	values             []*ole.VARIANT
}

// A dispatch pointer borrowed from a VARIANT stays valid until clear.
func (f *windowsFolder) clear() {
	for i := len(f.values) - 1; i >= 0; i-- {
		f.values[i].Clear()
	}
}
func (f *windowsFolder) invoke(d *ole.IDispatch, kind int16, name string, args ...any) (*ole.VARIANT, error) {
	if err := f.ctx.Err(); err != nil {
		return nil, err
	}
	if d == nil {
		return nil, errService
	}
	v, err := d.InvokeWithOptionalArgs(name, kind, args)
	if v != nil {
		f.values = append(f.values, v)
	}
	if v == nil && err == nil {
		return nil, errService
	}
	if err != nil && !(name == "GetTask" && hasHRESULT(err, 0x80070002)) {
		return nil, schedulerError(name, err)
	}
	return v, err
}

func (f *windowsFolder) read() (taskInfo, error) {
	return f.readWith(f.taskPath)
}

func (f *windowsFolder) readWith(parse func(string) (string, error)) (taskInfo, error) {
	f.registered = nil
	obj, err := f.invoke(f.folder, ole.DISPATCH_METHOD, "GetTask", f.name)
	if err != nil {
		if hasHRESULT(err, 0x80070002) {
			return taskInfo{}, nil
		}
		return taskInfo{}, err
	}
	f.registered = obj.ToIDispatch()
	doc, err := f.invoke(f.registered, ole.DISPATCH_PROPERTYGET, "Xml")
	if err != nil {
		return taskInfo{}, err
	}
	path, err := parse(doc.ToString())
	if err != nil {
		return taskInfo{}, err
	}
	state, err := f.invoke(f.registered, ole.DISPATCH_PROPERTYGET, "State")
	if err != nil {
		return taskInfo{}, err
	}
	if state.VT != ole.VT_I4 || state.Val < taskDisabled || state.Val > taskRunning {
		return taskInfo{}, errService
	}
	enabled, err := f.invoke(f.registered, ole.DISPATCH_PROPERTYGET, "Enabled")
	if err != nil {
		return taskInfo{}, err
	}
	on, ok := enabled.Value().(bool)
	if !ok {
		return taskInfo{}, errService
	}
	actual := int(state.Val)
	// Turning off the logon trigger may hide an active instance behind
	// TASK_STATE_DISABLED. Stop that instance on uninstall as well.
	if actual == taskReady || actual == taskDisabled {
		instances, err := f.invoke(f.registered, ole.DISPATCH_METHOD, "GetInstances", 0)
		if err != nil {
			return taskInfo{}, err
		}
		count, err := f.invoke(instances.ToIDispatch(), ole.DISPATCH_PROPERTYGET, "Count")
		if err != nil {
			return taskInfo{}, err
		}
		if count.VT != ole.VT_I4 || count.Val < 0 {
			return taskInfo{}, errService
		}
		if count.Val > 0 {
			actual = taskRunning
		}
	}
	return taskInfo{present: true, path: path, state: actual, enabled: on}, nil
}

func (f *windowsFolder) setEnabled(on bool) error {
	_, err := f.invoke(f.registered, ole.DISPATCH_PROPERTYPUT, "Enabled", on)
	return err
}
func (f *windowsFolder) stop() error {
	_, err := f.invoke(f.registered, ole.DISPATCH_METHOD, "Stop", 0)
	return err
}
func (f *windowsFolder) awaitExit() error {
	return waitAgentExit(f.ctx, f.agentLock)
}
func (f *windowsFolder) remove() error {
	_, err := f.invoke(f.folder, ole.DISPATCH_METHOD, "DeleteTask", f.name, 0)
	return err
}
func (f *windowsFolder) register(doc string, update bool) error {
	flags := 2 // TASK_CREATE, exclusive when first installing
	if update {
		flags = 4 // TASK_UPDATE
	}
	_, err := f.invoke(f.folder, ole.DISPATCH_METHOD, "RegisterTask", f.registerArgs(doc, flags)...)
	return err
}

func (f *windowsFolder) registerArgs(doc string, flags int) []any {
	// The XML principal already names the current SID. A second account
	// argument overrides that principal and expects an account name.
	const interactiveToken = 3
	return []any{f.name, doc, flags, nil, nil, interactiveToken}
}
func (f *windowsFolder) start() error {
	_, err := f.invoke(f.registered, ole.DISPATCH_METHOD, "Run", nil)
	return err
}
