//go:build darwin

package tray

import (
	"errors"
	"log"
	"runtime"
	"strings"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// The menu-bar UI, NSStatusItem driven through purego (no cgo, D1493). This is
// the only file that imports purego, so Windows and Linux binaries never link it.
//
// Cocoa wants the process's first thread: init locks the main goroutine to it
// and cmdTray calls UI.Run from main before anything else blocks. Every AppKit
// call happens on that thread. The poll goroutine reaches it only through a
// mutex-guarded slot plus performSelectorOnMainThread:, never by calling AppKit.

// init, not Run: only init guarantees the main goroutine stays on the process's
// first thread. It pins every darwin command's main goroutine, which costs the
// others nothing.
func init() { runtime.LockOSThread() }

const (
	appKitPath         = "/System/Library/Frameworks/AppKit.framework/AppKit"
	activationPolicy   = 1  // NSApplicationActivationPolicyAccessory: no Dock icon
	variableLength     = -1 // NSVariableStatusItemLength
	iconPoints         = 18
	iconPixels         = 2 * iconPoints // rendered @2x
	eventApplicationEv = 15             // NSEventTypeApplicationDefined
)

// selectorActions maps each target selector to its menu action and key
// equivalent. No images: macOS 27 hides menu symbols by default (D1495).
var selectorActions = []struct {
	sel    string
	action Action
	key    string
}{
	{"openAtlas:", ActionOpenAtlas, "o"},
	{"restartService:", ActionRestart, "r"},
	{"openLog:", ActionOpenLog, "l"},
	{"quitTray:", ActionQuit, "q"},
}

// Layout of an information row's view, in points. rowInset lines its text up
// with the action titles.
const (
	rowInset    = 14
	rowPadV     = 3
	detailSize  = 11
	trailingGap = 24 // between a row's text and its trailing status

	autoresizeMinX  = 1 // NSViewMinXMargin
	autoresizeWidth = 2 // NSViewWidthSizable
)

const (
	selOpenKB = "openKB:"   // a KB row: the action is the sender's tag
	selStop   = "stopLoop:" // updates was closed: leave the run loop

	// NSMenuDelegate methods of the status menu; no menu item sends them.
	selMenuNeedsUpdate = "menuNeedsUpdate:" // the menu is about to open
	selMenuWillOpen    = "menuWillOpen:"
	selMenuDidClose    = "menuDidClose:"

	// NSApplicationDelegate: the run loop is up, take what arrived before it.
	selDidFinishLaunching = "applicationDidFinishLaunching:"

	// defaultMode is the value of NSDefaultRunLoopMode, where [NSApp run] waits.
	defaultMode = "kCFRunLoopDefaultMode"
)

type nsSize struct{ W, H float64 }
type nsPoint struct{ X, Y float64 }

// NewUI returns the menu-bar UI.
func NewUI() (UI, error) { return &macUI{}, nil }

// iconKey names one prepared image: the state and the warning dot.
type iconKey struct {
	state State
	warn  bool
}

type macUI struct {
	menu     Menu
	onAction func(Action)

	app, item, button, target objc.ID
	statusMenu                objc.ID
	snap                      Snapshot // the newest applied; read on the main thread only
	shown                     bool     // a snapshot was applied by applyPending; main thread only
	open                      bool     // the status menu is showing; main thread only
	images                    map[iconKey]objc.ID

	pending Slot // the newest snapshot not applied yet (#2183)
}

func s(name string) objc.SEL { return objc.RegisterName(name) }
func class(name string) objc.ID {
	return objc.ID(objc.GetClass(name))
}

func nsString(v string) objc.ID {
	return class("NSString").Send(s("stringWithUTF8String:"), v)
}

// pool runs fn inside an autorelease pool: setup and every update leak without
// one, and a pool drained out of order crashes.
func pool(fn func()) {
	p := class("NSAutoreleasePool").Send(s("alloc")).Send(s("init"))
	defer p.Send(s("drain"))
	fn()
}

// Run implements UI. The single-instance guard is SingleInstance, taken by
// cmdTray before the first poll.
func (u *macUI) Run(menu Menu, updates <-chan Snapshot, onAction func(Action)) error {
	u.menu, u.onAction = menu, onAction
	// AppKit (which pulls in Foundation) must be loaded before the first pool:
	// NSAutoreleasePool does not exist until then.
	if _, err := purego.Dlopen(appKitPath, purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
		return err
	}
	var err error
	pool(func() { err = u.setup() })
	if err != nil {
		return err
	}
	if err := u.initDispatch(); err != nil {
		return err
	}
	go u.feed(updates)
	u.app.Send(s("run"))
	pool(func() {
		class("NSStatusBar").Send(s("systemStatusBar")).Send(s("removeStatusItem:"), u.item)
	})
	return nil
}

func (u *macUI) setup() error {
	u.app = class("NSApplication").Send(s("sharedApplication"))
	u.app.Send(s("setActivationPolicy:"), activationPolicy)
	if err := u.registerTarget(); err != nil {
		return err
	}
	u.item = class("NSStatusBar").Send(s("systemStatusBar")).Send(s("statusItemWithLength:"), float64(variableLength))
	if u.item != 0 {
		u.item.Send(s("retain"))
		u.button = u.item.Send(s("button"))
	}
	if u.item == 0 || u.button == 0 {
		return errors.New("tray: the menu bar gave no status item (run it from a desktop login)")
	}
	u.images = map[iconKey]objc.ID{}
	for _, st := range []State{StateRunning, StateStarting, StateStopped, StateNotInstalled} {
		for _, warn := range []bool{false, true} {
			u.images[iconKey{st, warn}] = nsImage(PNG(st, iconPixels, warn), iconPoints)
		}
	}
	u.statusMenu = newMenu()
	u.statusMenu.Send(s("setDelegate:"), u.target)
	u.app.Send(s("setDelegate:"), u.target)
	u.item.Send(s("setMenu:"), u.statusMenu)
	u.apply(Snapshot{KBCount: -1})
	return nil
}

// registerTarget creates the delegate class (once per process) whose selectors
// the menu items send, and one instance of it.
func (u *macUI) registerTarget() error {
	var methods []objc.MethodDef
	for _, sa := range selectorActions {
		a := sa.action
		methods = append(methods, objc.MethodDef{Cmd: s(sa.sel), Fn: func(objc.ID, objc.SEL, objc.ID) {
			u.onAction(a)
			if a == ActionQuit {
				u.stop() // Quit leaves the tray only; the server keeps running
			}
		}})
	}
	methods = append(methods,
		objc.MethodDef{Cmd: s(selMenuNeedsUpdate), Fn: func(_ objc.ID, _ objc.SEL, menu objc.ID) {
			if menu == u.statusMenu {
				// The rows are read once more for the next opening; a result
				// that lands while the menu shows is applied by apply.
				u.onAction(ActionMenuOpened)
				u.applyPending() // whatever the wake-up missed
				u.refill()
			}
		}},
		objc.MethodDef{Cmd: s(selMenuWillOpen), Fn: func(_ objc.ID, _ objc.SEL, menu objc.ID) {
			if menu == u.statusMenu {
				u.open = true
			}
		}},
		objc.MethodDef{Cmd: s(selMenuDidClose), Fn: func(_ objc.ID, _ objc.SEL, menu objc.ID) {
			if menu == u.statusMenu {
				u.open = false
			}
		}},
		objc.MethodDef{Cmd: s(selOpenKB), Fn: func(_ objc.ID, _ objc.SEL, sender objc.ID) {
			u.onAction(Action(objc.Send[int](sender, s("tag"))))
		}},
		objc.MethodDef{Cmd: s(selDidFinishLaunching), Fn: func(objc.ID, objc.SEL, objc.ID) { u.applyPending() }},
		objc.MethodDef{Cmd: s(selStop), Fn: func(objc.ID, objc.SEL, objc.ID) { u.stop() }},
	)
	cls, err := objc.RegisterClass("CartographerTrayTarget", objc.GetClass("NSObject"), nil, nil, methods)
	if err != nil {
		return err
	}
	u.target = objc.ID(cls).Send(s("new"))
	return nil
}

// feed hands snapshots to the main thread. A closed updates channel is the
// caller's request to stop (cmdTray closes it on SIGINT/SIGTERM).
func (u *macUI) feed(updates <-chan Snapshot) {
	runtime.LockOSThread() // onMain's pool must drain on the thread that made it
	for sn := range updates {
		u.pending.Put(sn)
		u.wake()
	}
	u.onMain(selStop)
}

// Grand Central Dispatch's main queue is drained by the main run loop in every
// mode, the menu-tracking one included, and a block queued before [NSApp run]
// waits for it. performSelectorOnMainThread:, used first (42f59c85, 1ee675df),
// never delivered in a real Aqua session (#2183). The wake-up carries no data:
// the snapshot sits in pending, and applicationDidFinishLaunching: and
// menuNeedsUpdate: take it too, so a lost wake-up is harmless.
var (
	dispatchAsyncF func(queue, ctx, fn uintptr)
	mainQueue      uintptr
	applyCallback  uintptr
	applyTarget    *macUI // set by initDispatch before the first wake
)

func (u *macUI) initDispatch() error {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return err
	}
	if mainQueue, err = purego.Dlsym(lib, "_dispatch_main_q"); err != nil {
		return err
	}
	purego.RegisterLibFunc(&dispatchAsyncF, lib, "dispatch_async_f")
	applyTarget = u
	applyCallback = purego.NewCallback(func(uintptr) { applyTarget.applyPending() })
	return nil
}

// wake asks the main thread, from any goroutine, to apply the waiting snapshot.
func (u *macUI) wake() { dispatchAsyncF(mainQueue, 0, applyCallback) }

// onMain runs sel on the main thread in the default mode, where [NSApp run]
// waits (selStop only: dispatched in the common modes it never ran stop() on
// SIGTERM, #2031, test/macos/tray.sh).
func (u *macUI) onMain(sel string) {
	// Off the main thread: no run loop pool is active here, so bring our own.
	pool(func() {
		modes := class("NSArray").Send(s("arrayWithObject:"), nsString(defaultMode))
		u.target.Send(s("performSelectorOnMainThread:withObject:waitUntilDone:modes:"), s(sel), objc.ID(0), false, modes)
	})
}

func (u *macUI) applyPending() {
	if sn, ok := u.pending.Take(); ok {
		if !u.shown || sn.State != u.snap.State {
			// The UI side of the transition line: the poll's says what it saw,
			// this one what reached the menu (#2183; test/macos/tray.sh).
			log.Printf("tray: menu shows state %v", sn.State)
		}
		u.shown = true
		pool(func() { u.apply(sn) })
	}
}

// stop leaves [NSApp run]. stop: only takes effect after an event, so an
// application-defined one is posted (terminate: would exit(0) past Go's cleanup).
func (u *macUI) stop() {
	u.app.Send(s("stop:"), objc.ID(0))
	ev := class("NSEvent").Send(s("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:"),
		eventApplicationEv, nsPoint{}, 0, float64(0), 0, objc.ID(0), 0, 0, 0)
	u.app.Send(s("postEvent:atStart:"), ev, true)
}

// apply redraws the icon, its accessibility label and the menu for a snapshot
// (main thread only).
func (u *macUI) apply(sn Snapshot) {
	u.button.Send(s("setImage:"), u.images[iconKey{sn.State, sn.SurveyorKBs > 0}])
	// No tooltip on the button: AppKit decides when and where the box of one
	// shows, and on macOS 27 it has been seen leaving that box on the screen,
	// away from the icon, where nothing of the tray is. The line is the
	// button's accessibility label instead: the button carries an image and no
	// title, so without it a screen reader has nothing to read, and the menu
	// says everything the line said.
	u.button.Send(s("setAccessibilityLabel:"), nsString(StatusLine(sn)))

	prev := u.snap
	u.snap = sn // the menu is filled from it when it opens (menuNeedsUpdate:)
	if refillOpenMenu(u.open, prev, sn) {
		u.refill() // a result that lands while the menu shows is seen at once
	}
}

// refill replaces the rows of the status menu with those of the newest snapshot.
func (u *macUI) refill() {
	u.statusMenu.Send(s("removeAllItems"))
	u.fill(u.statusMenu, MenuItems(u.menu, u.snap))
}

// newMenu returns an empty NSMenu (retained: the owner releases it).
func newMenu() objc.ID {
	m := class("NSMenu").Send(s("alloc")).Send(s("initWithTitle:"), nsString("Cartographer"))
	m.Send(s("setAutoenablesItems:"), false) // we say which rows are enabled
	return m
}

// fill adds rows to m. The status menu is filled each time it opens, so the
// accent follows a light/dark switch and the rows the newest snapshot.
func (u *macUI) fill(m objc.ID, items []MenuItem) {
	for _, it := range items {
		var mi objc.ID
		switch {
		case it.Separator:
			m.Send(s("addItem:"), class("NSMenuItem").Send(s("separatorItem")))
			continue
		case it.Status:
			mi = u.infoItem(it)
		default:
			sel, key := selOpenKB, ""
			for _, sa := range selectorActions {
				if sa.action == it.Action {
					sel, key = sa.sel, sa.key
				}
			}
			if it.Children != nil {
				sel, key = "", "" // a submenu parent acts on nothing
			}
			mi = class("NSMenuItem").Send(s("alloc")).Send(s("initWithTitle:action:keyEquivalent:"), nsString(it.Text), s0(sel), nsString(key))
			if sel != "" {
				mi.Send(s("setTarget:"), u.target)
				mi.Send(s("setTag:"), int(it.Action))
			}
			if it.Children != nil {
				sub := newMenu()
				u.fill(sub, it.Children)
				mi.Send(s("setSubmenu:"), sub)
				sub.Send(s("release"))
			}
			mi.Send(s("setEnabled:"), it.Enabled)
		}
		m.Send(s("addItem:"), mi)
		mi.Send(s("release"))
	}
}

// infoItem is an information row as a menu item with a view, which is neither
// greyed (a disabled item) nor highlighted on hover (an enabled one) (D1495).
func (u *macUI) infoItem(it MenuItem) objc.ID {
	menuFont := class("NSFont").Send(s("menuFontOfSize:"), 0.0)
	size := objc.Send[float64](menuFont, s("pointSize"))
	text := nsColor("labelColor")
	var lines []objc.ID // top to bottom
	var trailing objc.ID
	switch {
	case it.Header:
		lines = append(lines, label(it.Text, class("NSFont").Send(s("boldSystemFontOfSize:"), size), text))
		if it.Detail != "" {
			lines = append(lines, label(it.Detail, class("NSFont").Send(s("systemFontOfSize:"), float64(detailSize)), text))
		}
	case it.Section:
		lines = append(lines, label(strings.ToUpper(it.Text), class("NSFont").Send(s("boldSystemFontOfSize:"), float64(detailSize)), u.accent()))
	default:
		lines = append(lines, label(it.Text, menuFont, text))
	}
	if it.Badge != "" {
		trailing = label(it.Badge, menuFont, u.toneText(it.Tone))
	}

	x := float64(rowInset)
	view := class("NSView").Send(s("alloc")).Send(s("init"))
	var width, height float64
	sizes := make([]nsSize, len(lines))
	for i, l := range lines {
		sizes[i] = objc.Send[nsSize](l, s("fittingSize"))
		width = max(width, sizes[i].W)
		height += sizes[i].H
	}
	var tsize nsSize
	if trailing != 0 {
		tsize = objc.Send[nsSize](trailing, s("fittingSize"))
		width += trailingGap + tsize.W
	}
	total := x + width + rowInset
	view.Send(s("setFrameSize:"), nsSize{total, height + 2*rowPadV})
	// The menu widens a width-sizable view to its own width; the trailing
	// status keeps to the right edge, like a key equivalent.
	view.Send(s("setAutoresizingMask:"), autoresizeWidth)
	y := float64(rowPadV) // AppKit's y grows upwards: lay out from the bottom line
	for i := len(lines) - 1; i >= 0; i-- {
		lines[i].Send(s("setFrameOrigin:"), nsPoint{x, y})
		view.Send(s("addSubview:"), lines[i])
		y += sizes[i].H
	}
	if trailing != 0 { // on the first line's baseline row
		trailing.Send(s("setFrameOrigin:"), nsPoint{total - rowInset - tsize.W, y - sizes[0].H + (sizes[0].H-tsize.H)/2})
		trailing.Send(s("setAutoresizingMask:"), autoresizeMinX)
		view.Send(s("addSubview:"), trailing)
	}
	mi := class("NSMenuItem").Send(s("alloc")).Send(s("init"))
	mi.Send(s("setView:"), view)
	view.Send(s("release"))
	return mi
}

// dark reports whether menus are drawn dark right now.
func (u *macUI) dark() bool {
	name := u.app.Send(s("effectiveAppearance")).Send(s("name"))
	return name != 0 && objc.Send[bool](name, s("containsString:"), nsString("Dark"))
}

// accent is the brand accent (docs/brand/index.md): sage on dark, pine on light.
func (u *macUI) accent() objc.ID { return u.toneText(ToneOK) }

// toneText is the colour of a row's trailing status: the fixed colour of
// toneTable for the current appearance (tone.go, checked for contrast against
// the menu), else the system label colour.
func (u *macUI) toneText(t Tone) objc.ID {
	c, ok := toneColor(t, u.dark())
	if !ok {
		return nsColor("labelColor")
	}
	return class("NSColor").Send(s("colorWithSRGBRed:green:blue:alpha:"),
		float64(c.R)/255, float64(c.G)/255, float64(c.B)/255, 1.0)
}

func nsColor(name string) objc.ID { return class("NSColor").Send(s(name)) }

// label is a non-editable text field. The attribute keys are the values of
// NSFontAttributeName and NSForegroundColorAttributeName.
func label(text string, font, color objc.ID) objc.ID {
	attrs := class("NSMutableDictionary").Send(s("dictionary"))
	attrs.Send(s("setObject:forKey:"), font, nsString("NSFont"))
	attrs.Send(s("setObject:forKey:"), color, nsString("NSColor"))
	str := class("NSAttributedString").Send(s("alloc")).Send(s("initWithString:attributes:"), nsString(text), attrs)
	str.Send(s("autorelease"))
	return class("NSTextField").Send(s("labelWithAttributedString:"), str)
}

func s0(name string) objc.SEL {
	if name == "" {
		return 0
	}
	return s(name)
}

// nsImage turns PNG bytes into a template NSImage of points x points, which the
// system tints for light and dark menu bars.
func nsImage(png []byte, points float64) objc.ID {
	data := class("NSData").Send(s("dataWithBytes:length:"), unsafe.Pointer(&png[0]), len(png))
	img := class("NSImage").Send(s("alloc")).Send(s("initWithData:"), data)
	img.Send(s("setSize:"), nsSize{points, points})
	img.Send(s("setTemplate:"), true)
	return img
}
