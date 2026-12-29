package main

/*
#cgo darwin CFLAGS: -x objective-c
#cgo darwin LDFLAGS: -framework Cocoa
#import <Cocoa/Cocoa.h>

static void presentMacDialog(void *windowPtr) {
	if (windowPtr == NULL) {
		return;
	}
	NSWindow *win = (__bridge NSWindow *)windowPtr;
	[NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
	[win setLevel:NSFloatingWindowLevel];
	[win center];
	[win makeKeyAndOrderFront:nil];
	[NSApp activateIgnoringOtherApps:YES];
}

static void recenterMacDialog(void *windowPtr) {
	if (windowPtr == NULL) {
		return;
	}
	NSWindow *win = (__bridge NSWindow *)windowPtr;
	[win center];
}
*/
import "C"

import (
	"encoding/json"
	"errors"

	webview "github.com/webview/webview_go"
)

// showWebDialog shows page in a WebKit window and returns what the page
// passed to dialogDone, or nil if the window was closed. The web view package
// keeps this process's main goroutine on the main thread, as Cocoa needs.
func showWebDialog(win dialogWindow, page string) (json.RawMessage, error) {
	w := webview.New(false)
	if w == nil {
		return nil, errors.New("WebKit webview is not available")
	}
	defer w.Destroy()
	w.SetTitle(win.Title)
	w.SetSize(win.Width, win.Height, webview.HintFixed)
	C.presentMacDialog(w.Window())
	var answer json.RawMessage
	w.Bind("dialogFit", func(height int) {
		w.SetSize(win.Width, height, webview.HintFixed)
		C.recenterMacDialog(w.Window())
	})
	w.Bind("dialogDone", func(a json.RawMessage) {
		answer = a
		w.Terminate()
	})
	w.SetHtml(page)
	w.Run()
	return answer, nil
}
