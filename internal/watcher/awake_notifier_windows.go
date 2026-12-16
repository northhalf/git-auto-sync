package watcher

import (
	"context"
	"log/slog"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                      = windows.NewLazySystemDLL("user32.dll")
	procRegisterSuspendResume   = user32.NewProc("RegisterSuspendResumeNotification")
	procUnregisterSuspendResume = user32.NewProc("UnregisterSuspendResumeNotification")
)

const (
	// deviceNotifyCallback selects the callback delivery mode for RegisterSuspendResumeNotification,
	// where the recipient is a pointer to a DEVICE_NOTIFY_SUBSCRIBE_PARAMETERS structure instead of a
	// window handle.
	deviceNotifyCallback = 0x00000002

	// pbtApmResumAutomatic is delivered every time the system resumes from a low-power state, including
	// unattended (remote wake) resumes.
	pbtApmResumAutomatic = 0x00000012

	// pbtApmResumSuspend is delivered after pbtApmResumAutomatic when the resume follows user input,
	// such as a key press or power button.
	pbtApmResumSuspend = 0x00000007
)

// deviceNotifySubscribeParameters mirrors the Win32 DEVICE_NOTIFY_SUBSCRIBE_PARAMETERS structure: a
// callback function pointer plus an opaque context pointer that Windows passes back to the callback.
type deviceNotifySubscribeParameters struct {
	callback uintptr
	context  uintptr
}

// deviceNotifyCallbackRoutine is the Win32 callback signature. Windows invokes it on suspend and
// resume events; Type carries the PBT_APM* event code. Returning ERROR_SUCCESS (0) acknowledges the
// notification.
type deviceNotifyCallbackRoutine func(context uintptr, eventType uint32, setting uintptr) uintptr

var windowsAwakeHub = newAwakeHub(startWindowsAwakeSource)

// windowsSubscribeParams and windowsCallbackHandle stay alive for the process lifetime so Windows
// never calls into freed callback state across watcher restarts.
var (
	windowsSubscribeParams deviceNotifySubscribeParameters
	windowsCallbackHandle  windows.Handle
)

// @description    Calls the Win32 RegisterSuspendResumeNotification with a callback recipient.
//
// registerSuspendResumeNotificationWrap wraps the DEVICE_NOTIFY_CALLBACK form of the power
// notification registration so the caller does not touch LazyProc directly. A null return value is
// translated into the errno reported by GetLastError, or syscall.EINVAL when Windows reports none.
//
// @param           params  "pointer to the callback subscribe parameters Windows invokes on power events"
//
// @param           flags   "DEVICE_NOTIFY_* flags; pass deviceNotifyCallback for callback delivery"
//
// @return          handle  "notification handle to pass to unregisterSuspendResumeNotificationWrap"
//
// @return          error   "nil on success, or the errno from GetLastError when registration fails"
func registerSuspendResumeNotificationWrap(params *deviceNotifySubscribeParameters, flags uint32) (windows.Handle, error) {
	handle, _, err := procRegisterSuspendResume.Call(uintptr(unsafe.Pointer(params)), uintptr(flags))
	if handle == 0 {
		if err == windows.Errno(0) {
			return 0, syscall.EINVAL
		}
		return 0, err
	}
	return windows.Handle(handle), nil
}

// @description    Releases a power notification handle so Windows stops invoking its callback.
//
// unregisterSuspendResumeNotificationWrap wraps UnregisterSuspendResumeNotification so the caller
// does not touch LazyProc directly. It is safe to call once per handle returned by
// registerSuspendResumeNotificationWrap.
//
// @param           handle  "notification handle returned by registerSuspendResumeNotificationWrap"
//
// @return          error   "nil on success, or the errno from GetLastError when unregistration fails"
func unregisterSuspendResumeNotificationWrap(handle windows.Handle) error {
	r, _, err := procUnregisterSuspendResume.Call(uintptr(handle))
	if r == 0 {
		return err
	}
	return nil
}

// @description    Registers the process-wide Windows power notification callback once.
//
// startWindowsAwakeSource allocates a single windows.NewCallback slot for the process so repeated
// watcher restarts or configuration reloads never exhaust Go's fixed Win32 callback table. When
// registration fails, it logs and degrades to a no-op.
//
// @param           broadcast  "callback invoked on each Windows resume event"
//
// @return          error      "always nil; registration failures degrade to a no-op"
func startWindowsAwakeSource(broadcast func()) error {
	callback := func(_ uintptr, eventType uint32, _ uintptr) uintptr {
		if eventType == pbtApmResumAutomatic || eventType == pbtApmResumSuspend {
			broadcast()
		}
		return 0
	}

	windowsSubscribeParams = deviceNotifySubscribeParameters{
		callback: windows.NewCallback(deviceNotifyCallbackRoutine(callback)),
	}
	handle, err := registerSuspendResumeNotificationWrap(&windowsSubscribeParams, deviceNotifyCallback)
	if err != nil {
		slog.Info("awake notifier disabled", "reason", "register suspend-resume failed", "error", err)
		return nil
	}
	windowsCallbackHandle = handle
	slog.Info("awake notifier started")
	return nil
}

// AwakeNotifierWindows forwards Windows resume events delivered through the shared process-wide
// RegisterSuspendResumeNotification hub. When registration fails it degrades to a no-op that never
// forwards events, so the watcher keeps running on its periodic and filesystem triggers.
type AwakeNotifierWindows struct {
	logger *slog.Logger
}

// @description    Creates the Windows wake notifier.
//
// NewAwakeNotifier returns a notifier backed by the shared process-wide Windows power callback hub.
//
// @param           logger  "repository-scoped logger retained for diagnostics"
//
// @return          *AwakeNotifierWindows  "notifier backed by the shared power callback hub"
//
// @return          error                  "always nil"
func NewAwakeNotifier(logger *slog.Logger) (*AwakeNotifierWindows, error) {
	return &AwakeNotifierWindows{logger: logger}, nil
}

// @description    Subscribes to Windows resume events until cancellation.
//
// Start registers out with the shared Windows wake hub so it receives resume events until ctx is
// canceled without allocating additional Win32 callbacks.
//
// @param           ctx    "context whose cancellation unsubscribes out"
//
// @param           out    "channel that receives wake notifications"
//
// @return          error  "always nil; registration failures degrade to a no-op instead of an error"
func (a *AwakeNotifierWindows) Start(ctx context.Context, out chan<- bool) error {
	return windowsAwakeHub.subscribe(ctx, out)
}
