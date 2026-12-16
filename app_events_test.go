package tui

import (
	"testing"
	"time"
)

// mockViewable implements Viewable interface for testing
type mockViewable struct {
	root     *Element
	watchers []Watcher
}

func newMockViewable(root *Element, watchers ...Watcher) *mockViewable {
	return &mockViewable{root: root, watchers: watchers}
}

func (m *mockViewable) GetRoot() *Element {
	return m.root
}

func (m *mockViewable) GetWatchers() []Watcher {
	return m.watchers
}

// mockWatcher tracks whether Start was called
type mockWatcher struct {
	started     bool
	eventQueue  chan<- func()
	stopCh      <-chan struct{}
	startCalled chan struct{} // signaled when Start is called
}

func newMockWatcher() *mockWatcher {
	return &mockWatcher{
		startCalled: make(chan struct{}),
	}
}

func (m *mockWatcher) Start(eventQueue chan<- func(), stopCh <-chan struct{}) {
	m.started = true
	m.eventQueue = eventQueue
	m.stopCh = stopCh
	close(m.startCalled)
}

type mockComponentRoot struct{}

func (m *mockComponentRoot) Render(app *App) *Element { return New() }

type stopAwareWatcher struct {
	stopped chan struct{}
}

func newStopAwareWatcher() *stopAwareWatcher {
	return &stopAwareWatcher{stopped: make(chan struct{}, 1)}
}

func (w *stopAwareWatcher) Start(eventQueue chan<- func(), stopCh <-chan struct{}) {
	go func() {
		<-stopCh
		w.stopped <- struct{}{}
	}()
}

func TestApp_SetRoot_WithViewable(t *testing.T) {
	type tc struct {
		numWatchers int
		expectRoot  bool
	}

	tests := map[string]tc{
		"viewable with no watchers": {
			numWatchers: 0,
			expectRoot:  true,
		},
		"viewable with one watcher": {
			numWatchers: 1,
			expectRoot:  true,
		},
		"viewable with multiple watchers": {
			numWatchers: 3,
			expectRoot:  true,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			app := &App{
				focus:        newFocusManager(),
				buffer:       NewBuffer(80, 24),
				watcherQueue: make(chan func(), 256),
				merged:       make(chan Event, 256),
				stopCh:       make(chan struct{}),
			}

			root := New()
			watchers := make([]Watcher, tt.numWatchers)
			mockWatchers := make([]*mockWatcher, tt.numWatchers)
			for i := 0; i < tt.numWatchers; i++ {
				mw := newMockWatcher()
				mockWatchers[i] = mw
				watchers[i] = mw
			}

			view := newMockViewable(root, watchers...)
			app.SetRootView(view)

			// Verify root was set
			if tt.expectRoot && app.Root() != root {
				t.Error("Root() should return the root from Viewable")
			}

			// Verify all watchers were started
			for i, mw := range mockWatchers {
				if !mw.started {
					t.Errorf("Watcher %d was not started", i)
				}
				if mw.eventQueue != app.watcherQueue {
					t.Errorf("Watcher %d received wrong eventQueue", i)
				}
			}
		})
	}
}

func TestApp_SetRoot_WithElement(t *testing.T) {
	app := &App{
		focus:        newFocusManager(),
		buffer:       NewBuffer(80, 24),
		watcherQueue: make(chan func(), 256),
		merged:       make(chan Event, 256),
		stopCh:       make(chan struct{}),
	}

	root := New()
	app.SetRoot(root)

	if app.Root() != root {
		t.Error("Root() should return the element passed to SetRoot()")
	}
}

func TestApp_Run_EventLoopLogic(t *testing.T) {
	// Test the core event loop logic without a real terminal.
	// We simulate what Run() does: process events from events channel, check dirty, etc.

	app := &App{
		focus:        newFocusManager(),
		buffer:       NewBuffer(80, 24),
		merged:       make(chan Event, 256),
		watcherQueue: make(chan func(), 256),
		stopCh:       make(chan struct{}),
		stopped:      false,
	}

	// Queue an event
	var eventProcessed bool
	app.merged <- UpdateEvent{fn: func() {
		eventProcessed = true
	}}

	// Process one event manually (simulating the Run loop)
	select {
	case ev := <-app.merged:
		app.Dispatch(ev)
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Expected event in queue")
	}

	if !eventProcessed {
		t.Error("Event was not processed")
	}

	// Test that Stop() closes stopCh
	app.Stop()

	select {
	case <-app.stopCh:
		// Expected - stopCh was closed
	default:
		t.Error("Stop() should close stopCh")
	}
}

func TestApp_Stop_IsIdempotent(t *testing.T) {
	app := &App{
		focus:        newFocusManager(),
		buffer:       NewBuffer(80, 24),
		merged:       make(chan Event, 256),
		watcherQueue: make(chan func(), 256),
		stopCh:       make(chan struct{}),
		stopped:      false,
	}

	// First call should work
	app.Stop()

	if !app.stopped {
		t.Error("Stop() should set stopped to true")
	}

	// Second call should not panic
	app.Stop()

	// Still stopped
	if !app.stopped {
		t.Error("stopped should still be true after second Stop() call")
	}
}

func TestApp_SetRoot_ClearsRootComponent(t *testing.T) {
	app := &App{
		focus:        newFocusManager(),
		buffer:       NewBuffer(80, 24),
		merged:       make(chan Event, 256),
		watcherQueue: make(chan func(), 256),
		stopCh:       make(chan struct{}),
		mounts:       newMountState(),
	}

	app.SetRootComponent(&mockComponentRoot{})
	if app.rootComponent == nil {
		t.Fatal("expected rootComponent to be set after SetRootComponent")
	}

	app.SetRoot(New())
	if app.rootComponent != nil {
		t.Fatal("expected rootComponent to be cleared after SetRoot")
	}
}

func TestApp_SetRoot_StopsPreviousRootWatchers(t *testing.T) {
	app := &App{
		focus:        newFocusManager(),
		buffer:       NewBuffer(80, 24),
		merged:       make(chan Event, 256),
		watcherQueue: make(chan func(), 256),
		stopCh:       make(chan struct{}),
		mounts:       newMountState(),
	}

	w1 := newStopAwareWatcher()
	view1 := newMockViewable(New(), w1)
	app.SetRootView(view1)

	app.SetRoot(New())

	select {
	case <-w1.stopped:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected previous root watcher to be stopped")
	}
}

type pasteSpyComponent struct {
	name      string
	focusable bool
	focused   bool
	consume   bool
	received  []string
	children  []Component
	el        *Element
}

func (p *pasteSpyComponent) Render(app *App) *Element {
	opts := []Option{}
	if p.focusable {
		opts = append(opts, WithFocusable(true))
	}
	root := New(opts...)
	for _, c := range p.children {
		root.AddChild(app.MountInstance(p, c, c))
	}
	p.el = root
	return root
}

func (p *pasteSpyComponent) IsFocused() bool {
	return p.focused
}

func (p *pasteSpyComponent) HandlePaste(pe PasteEvent) bool {
	p.received = append(p.received, pe.Text)
	return p.consume
}

func TestApp_DispatchPaste(t *testing.T) {
	t.Run("routes to focused component before broadcast", func(t *testing.T) {
		app := &App{
			focus:        newFocusManager(),
			buffer:       NewBuffer(80, 24),
			watcherQueue: make(chan func(), 16),
			stopCh:       make(chan struct{}),
			mounts:       newMountState(),
		}
		defer close(app.stopCh)

		first := &pasteSpyComponent{name: "first", focusable: true, consume: true}
		second := &pasteSpyComponent{name: "second", focusable: true, consume: true}
		root := &pasteSpyComponent{name: "root", children: []Component{first, second}}
		app.SetRootComponent(root)
		app.FocusNext()
		app.FocusNext()
		second.focused = true

		if !app.Dispatch(PasteEvent{Text: "hello"}) {
			t.Fatal("Dispatch(PasteEvent) returned false, want true")
		}
		if len(first.received) != 0 {
			t.Errorf("unfocused first received %v, want none", first.received)
		}
		if len(second.received) != 1 || second.received[0] != "hello" {
			t.Errorf("focused second received %v, want [hello]", second.received)
		}
	})

	t.Run("skips unfocused focusQuerier and respects modal scope", func(t *testing.T) {
		app := &App{
			focus:        newFocusManager(),
			buffer:       NewBuffer(80, 24),
			watcherQueue: make(chan func(), 16),
			stopCh:       make(chan struct{}),
			mounts:       newMountState(),
		}
		defer close(app.stopCh)

		outside := &pasteSpyComponent{name: "outside", focusable: true, focused: true, consume: true}
		inside := &pasteSpyComponent{name: "inside", focusable: true, focused: true, consume: true}

		modalBox := New(WithFocusable(true))
		modalChild := app.MountInstance(nil, "inside", inside)
		modalBox.AddChild(modalChild)

		outsideEl := app.MountInstance(nil, "outside", outside)
		tree := New()
		tree.AddChild(outsideEl, modalBox)
		app.SetRoot(tree)

		// Trap focus to modalBox while outside was previously focused.
		app.focus.SetFocus(outsideEl)
		app.focus.ScopeTo(modalBox)

		if app.Dispatch(PasteEvent{Text: "scoped"}) != true {
			t.Fatal("expected paste inside modal scope to be consumed")
		}
		if len(outside.received) != 0 {
			t.Errorf("outside modal received %v, want none", outside.received)
		}
		if len(inside.received) != 1 || inside.received[0] != "scoped" {
			t.Errorf("inside modal received %v, want [scoped]", inside.received)
		}
	})
}
