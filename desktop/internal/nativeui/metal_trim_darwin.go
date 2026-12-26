//go:build darwin && cgo

package nativeui

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework QuartzCore

extern void mixtape_trim_metal_drawables(void);
*/
import "C"

func trimMetalDrawables() {
	C.mixtape_trim_metal_drawables()
}
