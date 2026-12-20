//go:build linux

package webview

/*
#cgo pkg-config: gtk+-3.0 webkit2gtk-4.1

#include <stdlib.h>
#include <string.h>
#include <signal.h>
#include <gtk/gtk.h>
#include <glib-unix.h>
#include <webkit2/webkit2.h>
#include <jsc/jsc.h>

extern void goWebViewOnIPC(char *msgJSON, char *nativeURI);
extern int  goWebViewDecideNavigation(char *uri, int isNewWindow);
extern void goWebViewLoadFinished(char *nativeURI);

static GtkWidget     *g_window  = NULL;
static WebKitWebView *g_webview = NULL;

static gboolean on_signal_quit(gpointer user_data) {
    (void)user_data;
    if (g_window != NULL) {
        gtk_widget_destroy(g_window);
        g_window = NULL;
        g_webview = NULL;
    } else {
        gtk_main_quit();
    }
    return G_SOURCE_REMOVE;
}

static void on_window_destroy(GtkWidget *widget, gpointer user_data) {
    (void)widget;
    (void)user_data;
    g_window = NULL;
    g_webview = NULL;
    gtk_main_quit();
}

static void on_script_message(WebKitUserContentManager *manager,
                              WebKitJavascriptResult *js_result,
                              gpointer user_data) {
    (void)manager;
    (void)user_data;
    if (g_webview == NULL || js_result == NULL) {
        return;
    }
    JSCValue *val = webkit_javascript_result_get_js_value(js_result);
    if (val == NULL) {
        return;
    }
    gchar *msg = NULL;
    if (jsc_value_is_string(val)) {
        msg = jsc_value_to_string(val);
    } else {
        msg = jsc_value_to_json(val, 0);
    }
    const gchar *uri = webkit_web_view_get_uri(g_webview);
    if (msg != NULL) {
        goWebViewOnIPC((char *)msg, (char *)(uri != NULL ? uri : ""));
        g_free(msg);
    }
}

static gboolean on_decide_policy(WebKitWebView *web_view,
                                 WebKitPolicyDecision *decision,
                                 WebKitPolicyDecisionType decision_type,
                                 gpointer user_data) {
    (void)user_data;
    if (decision_type != WEBKIT_POLICY_DECISION_TYPE_NAVIGATION_ACTION &&
        decision_type != WEBKIT_POLICY_DECISION_TYPE_NEW_WINDOW_ACTION) {
        return FALSE;
    }
    WebKitNavigationPolicyDecision *nav_dec = WEBKIT_NAVIGATION_POLICY_DECISION(decision);
    WebKitNavigationAction *action = webkit_navigation_policy_decision_get_navigation_action(nav_dec);
    if (action == NULL) {
        return FALSE;
    }
    WebKitURIRequest *req = webkit_navigation_action_get_request(action);
    const gchar *uri = req != NULL ? webkit_uri_request_get_uri(req) : "";
    int is_new = (decision_type == WEBKIT_POLICY_DECISION_TYPE_NEW_WINDOW_ACTION) ? 1 : 0;
    int verdict = goWebViewDecideNavigation((char *)(uri != NULL ? uri : ""), is_new);
    if (verdict == 1) {
        webkit_policy_decision_use(decision);
        return TRUE;
    }
    if (verdict == 2 && uri != NULL && web_view != NULL) {
        webkit_policy_decision_ignore(decision);
        webkit_web_view_load_uri(web_view, uri);
        return TRUE;
    }
    webkit_policy_decision_ignore(decision);
    return TRUE;
}

static void on_load_changed(WebKitWebView *web_view,
                            WebKitLoadEvent load_event,
                            gpointer user_data) {
    (void)user_data;
    if (load_event == WEBKIT_LOAD_FINISHED && web_view != NULL) {
        const gchar *uri = webkit_web_view_get_uri(web_view);
        goWebViewLoadFinished((char *)(uri != NULL ? uri : ""));
    }
}

static gboolean idle_eval_js(gpointer data) {
    char *js = (char *)data;
    if (g_webview != NULL && js != NULL) {
        webkit_web_view_evaluate_javascript(g_webview, js, -1, NULL, NULL, NULL, NULL, NULL);
    }
    free(js);
    return G_SOURCE_REMOVE;
}

static void mixtape_eval_js(const char *js) {
    if (js == NULL) return;
    char *copy = strdup(js);
    if (copy == NULL) return;
    g_idle_add(idle_eval_js, copy);
}

static gboolean idle_close_window(gpointer data) {
    (void)data;
    if (g_window != NULL) {
        gtk_widget_destroy(g_window);
        g_window = NULL;
        g_webview = NULL;
    } else {
        gtk_main_quit();
    }
    return G_SOURCE_REMOVE;
}

static void mixtape_close_window(void) {
    g_idle_add(idle_close_window, NULL);
}

static int mixtape_run_gtk(const char *wm_class,
                           const char *title,
                           const char *initial_url,
                           const char *user_agent,
                           const char *init_script,
                           int width,
                           int height,
                           int min_width,
                           int min_height,
                           double bg_r,
                           double bg_g,
                           double bg_b,
                           const char *bg_css) {
    gdk_set_program_class(wm_class);
    if (!gtk_init_check(0, NULL)) {
        return -1;
    }

    g_unix_signal_add(SIGTERM, on_signal_quit, NULL);
    g_unix_signal_add(SIGINT, on_signal_quit, NULL);

    GtkWidget *win = gtk_window_new(GTK_WINDOW_TOPLEVEL);
    gtk_window_set_title(GTK_WINDOW(win), title);
    gtk_window_set_default_size(GTK_WINDOW(win), width, height);

    GdkGeometry geom;
    memset(&geom, 0, sizeof(geom));
    geom.min_width = min_width;
    geom.min_height = min_height;
    gtk_window_set_geometry_hints(GTK_WINDOW(win), NULL, &geom, GDK_HINT_MIN_SIZE);

    if (bg_css != NULL && bg_css[0] != '\0') {
        GtkCssProvider *provider = gtk_css_provider_new();
        gtk_css_provider_load_from_data(provider, bg_css, -1, NULL);
        GtkStyleContext *ctx = gtk_widget_get_style_context(win);
        gtk_style_context_add_provider(ctx, GTK_STYLE_PROVIDER(provider), GTK_STYLE_PROVIDER_PRIORITY_APPLICATION);
        g_object_unref(provider);
    }

    WebKitUserContentManager *ucm = webkit_user_content_manager_new();
    if (init_script != NULL && init_script[0] != '\0') {
        WebKitUserScript *script = webkit_user_script_new(
            init_script,
            WEBKIT_USER_CONTENT_INJECT_TOP_FRAME,
            WEBKIT_USER_SCRIPT_INJECT_AT_DOCUMENT_START,
            NULL,
            NULL
        );
        webkit_user_content_manager_add_script(ucm, script);
        webkit_user_script_unref(script);
    }
    webkit_user_content_manager_register_script_message_handler(ucm, "mixtape");
    g_signal_connect(ucm, "script-message-received::mixtape", G_CALLBACK(on_script_message), NULL);

    WebKitWebView *webview = WEBKIT_WEB_VIEW(webkit_web_view_new_with_user_content_manager(ucm));
    g_object_unref(ucm);

    GdkRGBA bg;
    bg.red = bg_r;
    bg.green = bg_g;
    bg.blue = bg_b;
    bg.alpha = 1.0;
    webkit_web_view_set_background_color(webview, &bg);

    WebKitSettings *settings = webkit_web_view_get_settings(webview);
    if (user_agent != NULL && user_agent[0] != '\0') {
        webkit_settings_set_user_agent(settings, user_agent);
    }
    webkit_settings_set_enable_javascript(settings, TRUE);
    webkit_settings_set_javascript_can_open_windows_automatically(settings, FALSE);

    g_signal_connect(webview, "decide-policy", G_CALLBACK(on_decide_policy), NULL);
    g_signal_connect(webview, "load-changed", G_CALLBACK(on_load_changed), NULL);
    g_signal_connect(win, "destroy", G_CALLBACK(on_window_destroy), NULL);

    g_window = win;
    g_webview = webview;

    gtk_container_add(GTK_CONTAINER(win), GTK_WIDGET(webview));
    gtk_widget_show_all(win);

    if (initial_url != NULL && initial_url[0] != '\0') {
        webkit_web_view_load_uri(webview, initial_url);
    }

    gtk_main();
    return 0;
}
*/
import "C"

import (
	"encoding/json"
	"errors"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
)

var (
	activeMu  sync.RWMutex
	activeCfg *Config
)

//export goWebViewOnIPC
func goWebViewOnIPC(msgJSON *C.char, nativeURI *C.char) {
	rawMsg := C.GoString(msgJSON)
	uri := C.GoString(nativeURI)

	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if cfg == nil {
		return
	}

	var env ipcEnvelope
	if err := json.Unmarshal([]byte(rawMsg), &env); err != nil || env.ID == "" {
		return
	}

	// Execute IPC asynchronously so the GTK main loop never blocks.
	go func(id, method, pageURL string, params json.RawMessage) {
		if err := policy.VerifyMethodOrigin(method, pageURL, cfg.HubOrigin); err != nil {
			evalJS(formatResolveJS(id, false, map[string]string{
				"error":   err.Error(),
				"code":    "security_error",
				"domName": "SecurityError",
			}))
			return
		}
		if cfg.OnIPC == nil {
			evalJS(formatResolveJS(id, false, map[string]string{
				"error":   "IPC handler unavailable",
				"code":    "not_allowed",
				"domName": "NotAllowedError",
			}))
			return
		}
		res, err := cfg.OnIPC(method, pageURL, params)
		if err != nil {
			code := "not_allowed"
			domName := "NotAllowedError"
			if errors.Is(err, policy.ErrSecurity) {
				code = "security_error"
				domName = "SecurityError"
			}
			evalJS(formatResolveJS(id, false, map[string]string{
				"error":   err.Error(),
				"code":    code,
				"domName": domName,
			}))
			return
		}
		evalJS(formatResolveJS(id, true, res))
	}(env.ID, env.Method, uri, env.Params)
}

//export goWebViewDecideNavigation
func goWebViewDecideNavigation(rawURI *C.char, isNewWindow C.int) C.int {
	uriStr := C.GoString(rawURI)

	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if cfg == nil {
		return 0
	}

	u, err := url.Parse(uriStr)
	if err != nil {
		return 0
	}

	if isNewWindow != 0 {
		if policy.IsThisMachine(u, cfg.HubOrigin) {
			return 2
		}
		if cfg.OnOpenExternal != nil {
			go cfg.OnOpenExternal(uriStr)
		}
		return 0
	}

	if policy.OnHub(u, cfg.HubOrigin) || strings.EqualFold(u.Scheme, "about") {
		return 1
	}
	if cfg.OnOpenExternal != nil {
		go cfg.OnOpenExternal(uriStr)
	}
	return 0
}

//export goWebViewLoadFinished
func goWebViewLoadFinished(nativeURI *C.char) {
	uriStr := C.GoString(nativeURI)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if cfg != nil && cfg.OnLoadFinished != nil {
		go cfg.OnLoadFinished(uriStr)
	}
}

func evalJS(js string) {
	cJS := C.CString(js)
	defer C.free(unsafe.Pointer(cJS))
	C.mixtape_eval_js(cJS)
}

// Close requests a clean window close from any goroutine.
func Close() {
	C.mixtape_close_window()
}

// Run opens the single native GTK3 + WebKit2GTK 4.1 window and blocks until it is closed.
func Run(cfg Config) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if cfg.Title == "" {
		cfg.Title = "Mixtape"
	}
	if cfg.Width <= 0 {
		cfg.Width = policy.DefaultWindowWidth
	}
	if cfg.Height <= 0 {
		cfg.Height = policy.DefaultWindowHeight
	}
	if cfg.MinWidth <= 0 {
		cfg.MinWidth = policy.MinWindowWidth
	}
	if cfg.MinHeight <= 0 {
		cfg.MinHeight = policy.MinWindowHeight
	}
	if cfg.OnOpenExternal == nil {
		cfg.OnOpenExternal = func(u string) {
			if openErr := OpenExternalURL(u); openErr != nil {
				_ = openErr
			}
		}
	}

	bgR, bgG, bgB := 0xF5/255.0, 0xF2/255.0, 0xEB/255.0
	bgCSS := "window { background-color: #F5F2EB; }"
	if cfg.DarkMode {
		bgR, bgG, bgB = 0x0D/255.0, 0x0C/255.0, 0x10/255.0
		bgCSS = "window { background-color: #0D0C10; }"
	}

	activeMu.Lock()
	activeCfg = &cfg
	activeMu.Unlock()
	defer func() {
		activeMu.Lock()
		activeCfg = nil
		activeMu.Unlock()
	}()

	if cfg.AutoCloseTestMS > 0 {
		go func(ms int) {
			time.Sleep(time.Duration(ms) * time.Millisecond)
			Close()
		}(cfg.AutoCloseTestMS)
	}

	cWM := C.CString(policy.StartupWMClass)
	cTitle := C.CString(cfg.Title)
	cURL := C.CString(cfg.InitialURL)
	cUA := C.CString(cfg.UserAgent)
	cScript := C.CString(cfg.InitScript)
	cCSS := C.CString(bgCSS)
	defer C.free(unsafe.Pointer(cWM))
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cURL))
	defer C.free(unsafe.Pointer(cUA))
	defer C.free(unsafe.Pointer(cScript))
	defer C.free(unsafe.Pointer(cCSS))

	rc := C.mixtape_run_gtk(
		cWM, cTitle, cURL, cUA, cScript,
		C.int(cfg.Width), C.int(cfg.Height),
		C.int(cfg.MinWidth), C.int(cfg.MinHeight),
		C.double(bgR), C.double(bgG), C.double(bgB),
		cCSS,
	)
	if rc != 0 {
		return errors.New("GTK display initialization failed (no Wayland/X11/Broadway display available)")
	}
	return nil
}
