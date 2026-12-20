//go:build linux

package tray

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
)

const (
	sniObjectPath = dbus.ObjectPath("/StatusNotifierItem")
	menuObjPath   = dbus.ObjectPath("/MenuBar")
	sniIface      = "org.kde.StatusNotifierItem"
	menuIface     = "com.canonical.dbusmenu"
	watcherDest   = "org.kde.StatusNotifierWatcher"
	watcherPath   = dbus.ObjectPath("/StatusNotifierWatcher")
)

type sniPixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

type sniToolTip struct {
	IconName    string
	IconPixmap  []sniPixmap
	Title       string
	Description string
}

type menuLayoutItem struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []dbus.Variant
}

type linuxTray struct {
	conn   *dbus.Conn
	active bool
	mu     sync.Mutex
	closed bool
}

func (t *linuxTray) Active() bool {
	return t.active
}

func (t *linuxTray) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	t.closed = true
	if t.conn != nil {
		return t.conn.Close()
	}
	return nil
}

type sniService struct {
	cb Callbacks
}

func (s *sniService) Activate(_, _ int32) *dbus.Error {
	if s.cb.OnOpen != nil {
		go s.cb.OnOpen()
	}
	return nil
}

func (s *sniService) SecondaryActivate(_, _ int32) *dbus.Error {
	if s.cb.OnThisMachine != nil {
		go s.cb.OnThisMachine()
	}
	return nil
}

func (s *sniService) ContextMenu(_, _ int32) *dbus.Error {
	return nil
}

func (s *sniService) Scroll(_ int32, _ string) *dbus.Error {
	return nil
}

type dbusMenuService struct {
	cb Callbacks
}

func (m *dbusMenuService) buildMenuRoot() menuLayoutItem {
	item := func(id int32, label string) dbus.Variant {
		return dbus.MakeVariant(menuLayoutItem{
			ID: id,
			Props: map[string]dbus.Variant{
				"label":   dbus.MakeVariant(label),
				"enabled": dbus.MakeVariant(true),
				"visible": dbus.MakeVariant(true),
			},
			Children: []dbus.Variant{},
		})
	}
	sep := dbus.MakeVariant(menuLayoutItem{
		ID: 3,
		Props: map[string]dbus.Variant{
			"type":    dbus.MakeVariant("separator"),
			"visible": dbus.MakeVariant(true),
		},
		Children: []dbus.Variant{},
	})
	return menuLayoutItem{
		ID: 0,
		Props: map[string]dbus.Variant{
			"children-display": dbus.MakeVariant("submenu"),
		},
		Children: []dbus.Variant{
			item(1, "Open Mixtape"),
			item(2, "This machine"),
			sep,
			item(4, "Quit"),
		},
	}
}

func (m *dbusMenuService) GetLayout(parentID int32, _ int32, _ []string) (uint32, menuLayoutItem, *dbus.Error) {
	if parentID != 0 {
		return 1, menuLayoutItem{ID: parentID, Props: map[string]dbus.Variant{}, Children: []dbus.Variant{}}, nil
	}
	return 1, m.buildMenuRoot(), nil
}

func (m *dbusMenuService) GetGroupProperties(_ []int32, _ []string) ([]struct {
	ID    int32
	Props map[string]dbus.Variant
}, *dbus.Error) {
	return nil, nil
}

func (m *dbusMenuService) GetProperty(_ int32, _ string) (dbus.Variant, *dbus.Error) {
	return dbus.MakeVariant(""), nil
}

func (m *dbusMenuService) Event(id int32, eventID string, _ dbus.Variant, _ uint32) *dbus.Error {
	if eventID != "clicked" {
		return nil
	}
	switch id {
	case 1:
		if m.cb.OnOpen != nil {
			go m.cb.OnOpen()
		}
	case 2:
		if m.cb.OnThisMachine != nil {
			go m.cb.OnThisMachine()
		}
	case 4:
		if m.cb.OnQuit != nil {
			go m.cb.OnQuit()
		}
	}
	return nil
}

func (m *dbusMenuService) AboutToShow(_ int32) (bool, *dbus.Error) {
	return false, nil
}

func closeBusQuiet(conn *dbus.Conn) {
	if err := conn.Close(); err != nil {
		_ = err
	}
}

// Start connects to the Linux session D-Bus and exports a pure-Go StatusNotifierItem + DBusMenu.
// When no session D-Bus is available (e.g. headless environments), returns an inactive Handle with nil error.
func Start(cb Callbacks) (Handle, error) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return &linuxTray{active: false}, nil
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return &linuxTray{active: false}, fmt.Errorf("connect session bus: %w", err)
	}

	busName := fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", os.Getpid())
	reply, err := conn.RequestName(busName, dbus.NameFlagDoNotQueue)
	if err != nil {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
		return &linuxTray{active: false}, fmt.Errorf("request SNI bus name: %w", err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
		return &linuxTray{active: false}, nil
	}

	sni := &sniService{cb: cb}
	menu := &dbusMenuService{cb: cb}
	if exportErr := conn.Export(sni, sniObjectPath, sniIface); exportErr != nil {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
		return nil, fmt.Errorf("export SNI: %w", exportErr)
	}
	if exportErr := conn.Export(menu, menuObjPath, menuIface); exportErr != nil {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
		return nil, fmt.Errorf("export DBusMenu: %w", exportErr)
	}

	w, h, pix := cassetteIconARGB()
	pixmaps := []sniPixmap{{Width: w, Height: h, Data: pix}}
	propsSpec := prop.Map{
		sniIface: {
			"Category":   {Value: "ApplicationStatus", Writable: false, Emit: prop.EmitTrue},
			"Id":         {Value: "mixtape-desktop", Writable: false, Emit: prop.EmitTrue},
			"Title":      {Value: "Mixtape", Writable: false, Emit: prop.EmitTrue},
			"Status":     {Value: "Active", Writable: false, Emit: prop.EmitTrue},
			"IconName":   {Value: "", Writable: false, Emit: prop.EmitTrue},
			"IconPixmap": {Value: pixmaps, Writable: false, Emit: prop.EmitTrue},
			"Menu":       {Value: menuObjPath, Writable: false, Emit: prop.EmitTrue},
			"ItemIsMenu": {Value: false, Writable: false, Emit: prop.EmitTrue},
			"ToolTip": {
				Value: sniToolTip{
					IconName:    "",
					IconPixmap:  pixmaps,
					Title:       "Mixtape",
					Description: "Mixtape Desktop",
				},
				Writable: false,
				Emit:     prop.EmitTrue,
			},
		},
	}
	props, err := prop.Export(conn, sniObjectPath, propsSpec)
	if err != nil {
		closeBusQuiet(conn)
		return nil, fmt.Errorf("export SNI props: %w", err)
	}

	menuPropsSpec := prop.Map{
		menuIface: {
			"Version":       {Value: uint32(3), Writable: false, Emit: prop.EmitFalse},
			"TextDirection": {Value: "ltr", Writable: false, Emit: prop.EmitFalse},
			"Status":        {Value: "normal", Writable: false, Emit: prop.EmitFalse},
		},
	}
	menuProps, err := prop.Export(conn, menuObjPath, menuPropsSpec)
	if err != nil {
		closeBusQuiet(conn)
		return nil, fmt.Errorf("export DBusMenu props: %w", err)
	}

	sniNode := &introspect.Node{
		Name: string(sniObjectPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       sniIface,
				Methods:    introspect.Methods(sni),
				Properties: props.Introspection(sniIface),
			},
		},
	}
	if err := conn.Export(introspect.NewIntrospectable(sniNode), sniObjectPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		closeBusQuiet(conn)
		return nil, fmt.Errorf("export SNI introspect: %w", err)
	}

	menuNode := &introspect.Node{
		Name: string(menuObjPath),
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name:       menuIface,
				Methods:    introspect.Methods(menu),
				Properties: menuProps.Introspection(menuIface),
			},
		},
	}
	if err := conn.Export(introspect.NewIntrospectable(menuNode), menuObjPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		closeBusQuiet(conn)
		return nil, fmt.Errorf("export DBusMenu introspect: %w", err)
	}

	// Best-effort registration with org.kde.StatusNotifierWatcher (Waybar, KDE, GNOME AppIndicator).
	watcher := conn.Object(watcherDest, watcherPath)
	call := watcher.Call(watcherDest+".RegisterStatusNotifierItem", 0, string(sniObjectPath))
	registered := call.Err == nil
	return &linuxTray{
		conn:   conn,
		active: registered,
	}, nil
}

// Run blocks until ctx is canceled. On Linux, D-Bus tray callbacks run on godbus goroutines.
func Run(ctx context.Context) {
	<-ctx.Done()
}
