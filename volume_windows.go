package main

import (
	"math"
	"runtime"
	"syscall"
	"unsafe"
)

// Reading and setting Windows' master volume goes through the Core Audio
// COM interfaces, so the remote can show the real level.

type guid struct {
	d1 uint32
	d2 uint16
	d3 uint16
	d4 [8]byte
}

var (
	ole32            = syscall.NewLazyDLL("ole32.dll")
	procCoInitialize = ole32.NewProc("CoInitializeEx")
	procCoCreate     = ole32.NewProc("CoCreateInstance")

	clsidDeviceEnumerator = guid{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidDeviceEnumerator   = guid{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidEndpointVolume     = guid{0x5CDF2C82, 0x841E, 0x4546, [8]byte{0x97, 0x22, 0x0C, 0xF7, 0x40, 0x78, 0x22, 0x9A}}
)

// method calls entry n of a COM object's vtable.
func method(obj unsafe.Pointer, n int, args ...uintptr) uintptr {
	vtbl := *(*unsafe.Pointer)(obj)
	fn := *(*uintptr)(unsafe.Add(vtbl, n*int(unsafe.Sizeof(uintptr(0)))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(obj)}, args...)...)
	return r
}

func release(obj unsafe.Pointer) {
	if obj != nil {
		method(obj, 2)
	}
}

var volJobs = make(chan func(endpoint unsafe.Pointer), 8)

// COM wants one thread that stays put.
func volWorker() {
	runtime.LockOSThread()
	procCoInitialize.Call(0, 0)
	for job := range volJobs {
		var enum, dev, ep unsafe.Pointer
		hr, _, _ := procCoCreate.Call(uintptr(unsafe.Pointer(&clsidDeviceEnumerator)), 0, 1 /* in-process */, uintptr(unsafe.Pointer(&iidDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)))
		if hr == 0 && enum != nil {
			// GetDefaultAudioEndpoint(eRender, eMultimedia)
			if method(enum, 4, 0, 1, uintptr(unsafe.Pointer(&dev))) == 0 && dev != nil {
				// Activate(IID_IAudioEndpointVolume, CLSCTX_ALL)
				method(dev, 3, uintptr(unsafe.Pointer(&iidEndpointVolume)), 23, 0, uintptr(unsafe.Pointer(&ep)))
			}
		}
		job(ep)
		release(ep)
		release(dev)
		release(enum)
	}
}

func init() { go volWorker() }

func withEndpoint(f func(ep unsafe.Pointer) bool) bool {
	done := make(chan bool, 1)
	volJobs <- func(ep unsafe.Pointer) { done <- ep != nil && f(ep) }
	return <-done
}

// platVolumeGet reads the computer's own volume (0-100) and mute.
func platVolumeGet() (level int, muted bool, ok bool) {
	ok = withEndpoint(func(ep unsafe.Pointer) bool {
		var scalar float32
		var mute int32
		if method(ep, 9, uintptr(unsafe.Pointer(&scalar))) != 0 { // GetMasterVolumeLevelScalar
			return false
		}
		method(ep, 15, uintptr(unsafe.Pointer(&mute))) // GetMute
		level, muted = int(math.Round(float64(scalar)*100)), mute != 0
		return true
	})
	return
}

// platVolumeSet sets the computer's volume and mute.
func platVolumeSet(level int, muted bool) bool {
	return withEndpoint(func(ep unsafe.Pointer) bool {
		m := uintptr(0)
		if muted {
			m = 1
		}
		method(ep, 14, m, 0) // SetMute
		// SetMasterVolumeLevelScalar: the float travels as its bit pattern.
		return method(ep, 7, uintptr(math.Float32bits(float32(level)/100)), 0) == 0
	})
}
