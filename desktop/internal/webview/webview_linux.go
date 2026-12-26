//go:build linux && cgo

package webview

/*
#cgo pkg-config: gtk+-3.0 webkit2gtk-4.1

#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include <signal.h>
#ifdef __GLIBC__
#include <malloc.h>
#endif
#include <gtk/gtk.h>
#include <glib-unix.h>
#include <webkit2/webkit2.h>
#include <jsc/jsc.h>

extern void  goWebViewOnIPC(char *msgJSON, char *nativeURI);
extern int   goWebViewDecideNavigation(char *uri, int isNewWindow);
extern int   goWebViewDecideLinuxNavigation(char *uri, int navType, int isUserGesture, int isRedirect);
extern int   goWebViewDecideMainFrameResponse(char *uri);
extern void  goWebViewLoadFinished(char *nativeURI);
extern void  goWebViewOnWindowIdle(int idle);
extern int   goWebViewIsAllowedRestoreURL(char *uri);
extern int   goWebViewParseHibernateCheck(char *jsonStr, char *nativeURL, char *lastValidURL, char **outURL, int *outScrollX, int *outScrollY);
extern void  goWebViewFreeOSMemory(void);
extern char *goWebViewBuildLoadFailedHTML(char *failingURI, char *errMsg, char **outRetryURI);
extern char *goWebViewBuildTerminatedHTML(char *currentURI, int reason, char **outRetryURI);

static GtkWidget        *g_window                 = NULL;
static WebKitWebView    *g_webview                = NULL;
static WebKitWebContext *g_web_ctx                = NULL;
static gboolean          g_net_mps_initialized    = FALSE;
static gchar            *g_wm_class               = NULL;
static gchar            *g_user_agent             = NULL;
static gchar            *g_init_script            = NULL;
static gchar            *g_local_init_script      = NULL;
static gchar            *g_cookie_path            = NULL;
static int               g_is_ephemeral           = 0;
static double            g_bg_r                   = 0.0;
static double            g_bg_g                   = 0.0;
static double            g_bg_b                   = 0.0;
static gchar            *g_last_valid_url         = NULL;
static gchar            *g_hibernated_url         = NULL;
static gchar            *g_soft_idle_enter_js     = NULL;
static gchar            *g_soft_idle_exit_js      = NULL;
static gchar            *g_hibernate_check_js     = NULL;
static int               g_idle_secs              = 0;
static int               g_hibernate_secs         = 0;
static gboolean          g_window_focused         = TRUE;
static gboolean          g_window_iconified       = FALSE;
static gboolean          g_initial_load_done      = FALSE;
static gboolean          g_soft_idle              = FALSE;
static gboolean          g_hibernated             = FALSE;
static gboolean          g_hibernate_pending      = FALSE;
static guint64           g_hibernate_check_gen    = 0;
static guint             g_idle_timer_id          = 0;
static guint             g_hibernate_timer_id     = 0;
static guint             g_unresponsive_timer_id  = 0;
static int               g_hibernated_scroll_x    = 0;
static int               g_hibernated_scroll_y    = 0;
static gboolean          g_pending_scroll_restore = FALSE;
static gint64            g_watchdog_recoveries[2] = {0, 0};

static gboolean is_about_or_empty_uri(const gchar *uri) {
    if (uri == NULL || uri[0] == '\0') {
        return TRUE;
    }
    return g_ascii_strncasecmp(uri, "about:", 6) == 0;
}

static gboolean is_http_or_https_uri(const gchar *uri) {
    if (uri == NULL || uri[0] == '\0') {
        return FALSE;
    }
    if (g_ascii_strncasecmp(uri, "http://", 7) == 0 && uri[7] != '\0') {
        return TRUE;
    }
    if (g_ascii_strncasecmp(uri, "https://", 8) == 0 && uri[8] != '\0') {
        return TRUE;
    }
    return FALSE;
}

static void record_last_valid_url(const gchar *uri) {
    if (!is_http_or_https_uri(uri)) {
        return;
    }
    if (uri == g_last_valid_url) {
        return;
    }
    gchar *next = g_strdup(uri);
    g_free(g_last_valid_url);
    g_last_valid_url = next;
}

static void record_allowed_valid_url(const gchar *uri) {
    if (!is_http_or_https_uri(uri)) {
        return;
    }
    if (goWebViewIsAllowedRestoreURL((char *)uri) != 1) {
        return;
    }
    record_last_valid_url(uri);
}

static void clear_last_valid_url(void) {
    g_free(g_last_valid_url);
    g_last_valid_url = NULL;
}

static void cancel_background_timers(void) {
    if (g_idle_timer_id != 0) {
        g_source_remove(g_idle_timer_id);
        g_idle_timer_id = 0;
    }
    if (g_hibernate_timer_id != 0) {
        g_source_remove(g_hibernate_timer_id);
        g_hibernate_timer_id = 0;
    }
}

static void cancel_pending_hibernate_check(void) {
    g_hibernate_pending = FALSE;
    g_hibernate_check_gen++;
}

static void cancel_all_timers(void) {
    cancel_background_timers();
    if (g_unresponsive_timer_id != 0) {
        g_source_remove(g_unresponsive_timer_id);
        g_unresponsive_timer_id = 0;
    }
}

static void clear_hibernation_state(void) {
    cancel_all_timers();
    g_free(g_hibernated_url);
    g_hibernated_url = NULL;
    g_free(g_soft_idle_enter_js);
    g_soft_idle_enter_js = NULL;
    g_free(g_soft_idle_exit_js);
    g_soft_idle_exit_js = NULL;
    g_free(g_hibernate_check_js);
    g_hibernate_check_js = NULL;
    g_free(g_wm_class);
    g_wm_class = NULL;
    g_free(g_user_agent);
    g_user_agent = NULL;
    g_free(g_init_script);
    g_init_script = NULL;
    g_free(g_local_init_script);
    g_local_init_script = NULL;
    g_free(g_cookie_path);
    g_cookie_path = NULL;
    g_is_ephemeral = 0;
    g_idle_secs = 0;
    g_hibernate_secs = 0;
    g_window_focused = TRUE;
    g_window_iconified = FALSE;
    g_initial_load_done = FALSE;
    g_soft_idle = FALSE;
    g_hibernated = FALSE;
    cancel_pending_hibernate_check();
    g_hibernated_scroll_x = 0;
    g_hibernated_scroll_y = 0;
    g_pending_scroll_restore = FALSE;
    g_watchdog_recoveries[0] = 0;
    g_watchdog_recoveries[1] = 0;
}

// resolve_reload_url returns the URL to load when current_uri is empty or about:*
// and a valid http(s) last_valid_url is recorded, or NULL to perform a normal reload.
static const gchar *resolve_reload_url(const gchar *current_uri, const gchar *last_valid_url) {
    if (is_about_or_empty_uri(current_uri) && is_http_or_https_uri(last_valid_url)) {
        return last_valid_url;
    }
    return NULL;
}

// watchdog_allow_auto_recovery enforces at most 2 automatic unresponsive-renderer
// recoveries per 60-second sliding window.
static gboolean watchdog_allow_auto_recovery(gint64 now_usec) {
    const gint64 window_usec = 60 * G_USEC_PER_SEC;
    int recent = 0;
    for (int i = 0; i < 2; i++) {
        if (g_watchdog_recoveries[i] > 0 && (now_usec - g_watchdog_recoveries[i]) < window_usec) {
            recent++;
        }
    }
    if (recent >= 2) {
        return FALSE;
    }
    g_watchdog_recoveries[0] = g_watchdog_recoveries[1];
    g_watchdog_recoveries[1] = now_usec;
    return TRUE;
}

static void watchdog_reset_history(void) {
    g_watchdog_recoveries[0] = 0;
    g_watchdog_recoveries[1] = 0;
}

static gboolean on_soft_idle_timeout(gpointer user_data);
static gboolean on_hibernate_timeout(gpointer user_data);
static void create_and_attach_webview(void);

static void exit_soft_idle(void) {
    if (!g_soft_idle) {
        return;
    }
    g_soft_idle = FALSE;
    if (g_webview != NULL && !g_hibernated && g_soft_idle_exit_js != NULL && g_soft_idle_exit_js[0] != '\0') {
        webkit_web_view_evaluate_javascript(g_webview, g_soft_idle_exit_js, -1, NULL, NULL, NULL, NULL, NULL);
    }
    goWebViewOnWindowIdle(0);
}

static void wake_from_hibernation(const char *override_url) {
    cancel_all_timers();
    cancel_pending_hibernate_check();
    g_hibernated = FALSE;
    if (g_soft_idle) {
        g_soft_idle = FALSE;
        goWebViewOnWindowIdle(0);
    }

    const gchar *target = NULL;
    if (override_url != NULL && override_url[0] != '\0') {
        target = override_url;
        g_pending_scroll_restore = FALSE;
        g_hibernated_scroll_x = 0;
        g_hibernated_scroll_y = 0;
    } else {
        const gchar *candidate = (g_hibernated_url != NULL && g_hibernated_url[0] != '\0') ? g_hibernated_url : g_last_valid_url;
        if (candidate != NULL && candidate[0] != '\0' && goWebViewIsAllowedRestoreURL((char *)candidate) == 1) {
            target = candidate;
            g_pending_scroll_restore = (g_hibernated_scroll_x > 0 || g_hibernated_scroll_y > 0);
        } else {
            g_pending_scroll_restore = FALSE;
            g_hibernated_scroll_x = 0;
            g_hibernated_scroll_y = 0;
        }
    }

    gchar *target_copy = (target != NULL && target[0] != '\0') ? g_strdup(target) : NULL;
    g_free(g_hibernated_url);
    g_hibernated_url = NULL;

    if (g_webview == NULL && g_window != NULL) {
        create_and_attach_webview();
    }
    if (g_webview != NULL && target_copy != NULL) {
        record_allowed_valid_url(target_copy);
        webkit_web_view_load_uri(g_webview, target_copy);
    }
    g_free(target_copy);
}

static void update_background_timers(void) {
    if (g_window == NULL) {
        return;
    }
    if (g_window_focused && !g_window_iconified) {
        cancel_background_timers();
        cancel_pending_hibernate_check();
        if (g_hibernated || g_webview == NULL) {
            wake_from_hibernation(NULL);
        } else if (g_soft_idle) {
            exit_soft_idle();
        }
        return;
    }

    if (g_hibernated || g_webview == NULL || !g_initial_load_done) {
        return;
    }
    if (g_idle_secs > 0 && !g_soft_idle && g_idle_timer_id == 0) {
        g_idle_timer_id = g_timeout_add_seconds((guint)g_idle_secs, on_soft_idle_timeout, NULL);
    }
    if (g_hibernate_secs > 0 && !g_hibernate_pending && g_hibernate_timer_id == 0) {
        g_hibernate_timer_id = g_timeout_add_seconds((guint)g_hibernate_secs, on_hibernate_timeout, NULL);
    }
}

static gboolean on_soft_idle_timeout(gpointer user_data) {
    (void)user_data;
    g_idle_timer_id = 0;
    if (g_window == NULL || g_webview == NULL || g_hibernated || (g_window_focused && !g_window_iconified)) {
        return G_SOURCE_REMOVE;
    }
    if (!g_soft_idle) {
        g_soft_idle = TRUE;
        if (g_soft_idle_enter_js != NULL && g_soft_idle_enter_js[0] != '\0') {
            webkit_web_view_evaluate_javascript(g_webview, g_soft_idle_enter_js, -1, NULL, NULL, NULL, NULL, NULL);
        }
        goWebViewOnWindowIdle(1);
    }
    return G_SOURCE_REMOVE;
}

static void on_hibernate_check_done(GObject *source, GAsyncResult *res, gpointer user_data) {
    guint64 req_gen = 0;
    if (user_data != NULL) {
        req_gen = *(guint64 *)user_data;
        g_free(user_data);
    }

    GError *err = NULL;
    JSCValue *val = webkit_web_view_evaluate_javascript_finish(WEBKIT_WEB_VIEW(source), res, &err);

    if (req_gen == 0 || req_gen != g_hibernate_check_gen || !g_hibernate_pending ||
        g_window == NULL || g_webview == NULL || WEBKIT_WEB_VIEW(source) != g_webview ||
        g_hibernated || (g_window_focused && !g_window_iconified)) {
        if (req_gen == g_hibernate_check_gen) {
            g_hibernate_pending = FALSE;
        }
        if (err != NULL) g_error_free(err);
        if (val != NULL) g_object_unref(val);
        return;
    }
    g_hibernate_pending = FALSE;

    gchar *json_str = NULL;
    if (err == NULL && val != NULL && jsc_value_is_string(val)) {
        json_str = jsc_value_to_string(val);
    }
    if (err != NULL) g_error_free(err);
    if (val != NULL) g_object_unref(val);

    char *parsed_url = NULL;
    int scroll_x = 0;
    int scroll_y = 0;
    int allow_hibernate = 0;
    if (json_str != NULL) {
        const gchar *native_uri = webkit_web_view_get_uri(g_webview);
        const gchar *last_valid = (g_last_valid_url != NULL) ? g_last_valid_url : "";
        allow_hibernate = goWebViewParseHibernateCheck(
            (char *)json_str,
            (char *)(native_uri != NULL ? native_uri : ""),
            (char *)last_valid,
            &parsed_url,
            &scroll_x,
            &scroll_y
        );
        g_free(json_str);
    }

    if (!allow_hibernate || parsed_url == NULL || parsed_url[0] == '\0') {
        if (parsed_url != NULL) free(parsed_url);
        if (g_hibernate_secs > 0 && g_hibernate_timer_id == 0 && !g_hibernated &&
            (!g_window_focused || g_window_iconified)) {
            g_hibernate_timer_id = g_timeout_add_seconds((guint)g_hibernate_secs, on_hibernate_timeout, NULL);
        }
        return;
    }

    gchar *saved_url = g_strdup(parsed_url);
    free(parsed_url);

    if (saved_url == NULL || saved_url[0] == '\0') {
        g_free(saved_url);
        if (g_hibernate_secs > 0 && g_hibernate_timer_id == 0 && !g_hibernated &&
            (!g_window_focused || g_window_iconified)) {
            g_hibernate_timer_id = g_timeout_add_seconds((guint)g_hibernate_secs, on_hibernate_timeout, NULL);
        }
        return;
    }

    if (!g_soft_idle) {
        g_soft_idle = TRUE;
        goWebViewOnWindowIdle(1);
    }
    cancel_all_timers();

    g_free(g_hibernated_url);
    g_hibernated_url = saved_url;
    record_allowed_valid_url(g_hibernated_url);
    g_hibernated_scroll_x = scroll_x;
    g_hibernated_scroll_y = scroll_y;
    g_hibernated = TRUE;

    webkit_web_view_terminate_web_process(g_webview);
    if (g_web_ctx != NULL) {
        webkit_web_context_clear_cache(g_web_ctx);
    }
    // Destroy the WebKitWebView widget and release the WebKitWebContext so both
    // WebKitWebProcess and WebKitNetworkProcess exit and UI-side surfaces are reclaimed
    // while keeping GtkWindow intact on its workspace.
    gtk_widget_destroy(GTK_WIDGET(g_webview));
    g_webview = NULL;
    if (g_web_ctx != NULL) {
        g_object_unref(g_web_ctx);
        g_web_ctx = NULL;
    }
#ifdef __GLIBC__
    malloc_trim(0);
#endif
    goWebViewFreeOSMemory();
}

static gboolean on_hibernate_timeout(gpointer user_data) {
    (void)user_data;
    g_hibernate_timer_id = 0;
    if (g_window == NULL || g_webview == NULL || g_hibernated || g_hibernate_pending ||
        (g_window_focused && !g_window_iconified)) {
        return G_SOURCE_REMOVE;
    }
    if (g_hibernate_check_js == NULL || g_hibernate_check_js[0] == '\0') {
        return G_SOURCE_REMOVE;
    }
    g_hibernate_pending = TRUE;
    guint64 *gen_ptr = g_new(guint64, 1);
    *gen_ptr = ++g_hibernate_check_gen;
    webkit_web_view_evaluate_javascript(
        g_webview,
        g_hibernate_check_js,
        -1,
        NULL,
        NULL,
        NULL,
        on_hibernate_check_done,
        gen_ptr
    );
    return G_SOURCE_REMOVE;
}

static void on_window_is_active_changed(GObject *obj, GParamSpec *pspec, gpointer user_data) {
    (void)pspec;
    (void)user_data;
    if (obj == NULL) {
        return;
    }
    g_window_focused = gtk_window_is_active(GTK_WINDOW(obj));
    update_background_timers();
}

static gboolean on_window_state_event(GtkWidget *widget, GdkEventWindowState *ev, gpointer user_data) {
    (void)widget;
    (void)user_data;
    if (ev != NULL) {
        g_window_iconified = (ev->new_window_state & GDK_WINDOW_STATE_ICONIFIED) != 0;
        g_window_focused = (ev->new_window_state & GDK_WINDOW_STATE_FOCUSED) != 0;
        update_background_timers();
    }
    return FALSE;
}

static gboolean on_unresponsive_timeout(gpointer user_data) {
    (void)user_data;
    g_unresponsive_timer_id = 0;
    if (g_webview == NULL || g_hibernated) {
        return G_SOURCE_REMOVE;
    }
    if (webkit_web_view_get_is_web_process_responsive(g_webview)) {
        return G_SOURCE_REMOVE;
    }

    const gchar *cur = webkit_web_view_get_uri(g_webview);
    record_allowed_valid_url(cur);

    if (watchdog_allow_auto_recovery(g_get_monotonic_time())) {
        webkit_web_view_terminate_web_process(g_webview);
        if (is_http_or_https_uri(g_last_valid_url)) {
            webkit_web_view_load_uri(g_webview, g_last_valid_url);
        } else {
            webkit_web_view_reload(g_webview);
        }
        return G_SOURCE_REMOVE;
    }

    // Rate-limited (exceeded 2 auto-recoveries in 60s): terminate and render recovery HTML.
    const gchar *target = is_http_or_https_uri(g_last_valid_url) ? g_last_valid_url : (cur != NULL ? cur : "");
    char *retry_uri = NULL;
    char *html = goWebViewBuildTerminatedHTML((char *)target, 0, &retry_uri);
    webkit_web_view_terminate_web_process(g_webview);
    if (html != NULL) {
        const char *content_uri = (retry_uri != NULL && retry_uri[0] != '\0') ? retry_uri : "about:blank";
        webkit_web_view_load_alternate_html(g_webview, html, content_uri, NULL);
        free(html);
    }
    if (retry_uri != NULL) {
        free(retry_uri);
    }
    return G_SOURCE_REMOVE;
}

static void on_web_process_responsive_changed(GObject *obj, GParamSpec *pspec, gpointer user_data) {
    (void)pspec;
    (void)user_data;
    if (obj == NULL || g_webview == NULL) {
        return;
    }
    if (g_hibernated) {
        if (g_unresponsive_timer_id != 0) {
            g_source_remove(g_unresponsive_timer_id);
            g_unresponsive_timer_id = 0;
        }
        return;
    }
    if (webkit_web_view_get_is_web_process_responsive(WEBKIT_WEB_VIEW(obj))) {
        if (g_unresponsive_timer_id != 0) {
            g_source_remove(g_unresponsive_timer_id);
            g_unresponsive_timer_id = 0;
        }
        return;
    }
    if (g_unresponsive_timer_id == 0) {
        g_unresponsive_timer_id = g_timeout_add_seconds(12, on_unresponsive_timeout, NULL);
    }
}

static gboolean on_signal_quit(gpointer user_data) {
    (void)user_data;
    cancel_all_timers();
    if (g_window != NULL) {
        gtk_widget_destroy(g_window);
        g_window = NULL;
        g_webview = NULL;
    } else {
        gtk_main_quit();
    }
    clear_last_valid_url();
    clear_hibernation_state();
    return G_SOURCE_REMOVE;
}

static void on_window_destroy(GtkWidget *widget, gpointer user_data) {
    (void)widget;
    (void)user_data;
    cancel_all_timers();
    g_window = NULL;
    g_webview = NULL;
    clear_last_valid_url();
    clear_hibernation_state();
    gtk_main_quit();
}

static void on_script_message(WebKitUserContentManager *manager,
                              WebKitJavascriptResult *js_result,
                              gpointer user_data) {
    (void)manager;
    (void)user_data;
    if (g_hibernated || g_webview == NULL || js_result == NULL) {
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
    if (decision_type == WEBKIT_POLICY_DECISION_TYPE_NEW_WINDOW_ACTION) {
        WebKitNavigationPolicyDecision *nav_dec = WEBKIT_NAVIGATION_POLICY_DECISION(decision);
        WebKitNavigationAction *action = webkit_navigation_policy_decision_get_navigation_action(nav_dec);
        if (action == NULL) {
            webkit_policy_decision_ignore(decision);
            return TRUE;
        }
        WebKitURIRequest *req = webkit_navigation_action_get_request(action);
        const gchar *uri = req != NULL ? webkit_uri_request_get_uri(req) : "";
        int verdict = goWebViewDecideNavigation((char *)(uri != NULL ? uri : ""), 1);
        if (verdict == 2 && uri != NULL && web_view != NULL) {
            webkit_policy_decision_ignore(decision);
            webkit_web_view_load_uri(web_view, uri);
            return TRUE;
        }
        webkit_policy_decision_ignore(decision);
        return TRUE;
    }
    if (decision_type == WEBKIT_POLICY_DECISION_TYPE_NAVIGATION_ACTION) {
        WebKitNavigationPolicyDecision *nav_dec = WEBKIT_NAVIGATION_POLICY_DECISION(decision);
        WebKitNavigationAction *action = webkit_navigation_policy_decision_get_navigation_action(nav_dec);
        if (action == NULL) {
            webkit_policy_decision_ignore(decision);
            return TRUE;
        }
        WebKitURIRequest *req = webkit_navigation_action_get_request(action);
        const gchar *uri = req != NULL ? webkit_uri_request_get_uri(req) : "";
        WebKitNavigationType nav_type = webkit_navigation_action_get_navigation_type(action);
        int is_ug = webkit_navigation_action_is_user_gesture(action) ? 1 : 0;
        int is_redir = webkit_navigation_action_is_redirect(action) ? 1 : 0;
        int verdict = goWebViewDecideLinuxNavigation((char *)(uri != NULL ? uri : ""), (int)nav_type, is_ug, is_redir);
        if (verdict == 1) {
            webkit_policy_decision_use(decision);
            return TRUE;
        }
        webkit_policy_decision_ignore(decision);
        return TRUE;
    }
    if (decision_type == WEBKIT_POLICY_DECISION_TYPE_RESPONSE) {
        WebKitResponsePolicyDecision *resp_dec = WEBKIT_RESPONSE_POLICY_DECISION(decision);
        if (resp_dec == NULL) {
            webkit_policy_decision_ignore(decision);
            return TRUE;
        }
        if (!webkit_response_policy_decision_is_main_frame_main_resource(resp_dec)) {
            return FALSE;
        }
        WebKitURIRequest *req = webkit_response_policy_decision_get_request(resp_dec);
        if (req == NULL) {
            webkit_policy_decision_ignore(decision);
            return TRUE;
        }
        const gchar *req_uri = webkit_uri_request_get_uri(req);
        if (goWebViewDecideMainFrameResponse((char *)(req_uri != NULL ? req_uri : "")) != 1) {
            webkit_policy_decision_ignore(decision);
            return TRUE;
        }
        WebKitURIResponse *resp = webkit_response_policy_decision_get_response(resp_dec);
        if (resp != NULL) {
            const gchar *resp_uri = webkit_uri_response_get_uri(resp);
            if (resp_uri != NULL && resp_uri[0] != '\0') {
                if (goWebViewDecideMainFrameResponse((char *)resp_uri) != 1) {
                    webkit_policy_decision_ignore(decision);
                    return TRUE;
                }
            }
        }
        return FALSE;
    }
    return FALSE;
}

static gboolean on_load_failed(WebKitWebView *web_view,
                               WebKitLoadEvent load_event,
                               const gchar *failing_uri,
                               GError *error,
                               gpointer user_data) {
    (void)load_event;
    (void)user_data;
    if (g_hibernated) {
        return TRUE;
    }
    if (error != NULL) {
        if (g_error_matches(error, WEBKIT_NETWORK_ERROR, WEBKIT_NETWORK_ERROR_CANCELLED) ||
            g_error_matches(error, WEBKIT_POLICY_ERROR, WEBKIT_POLICY_ERROR_FRAME_LOAD_INTERRUPTED_BY_POLICY_CHANGE) ||
            g_error_matches(error, WEBKIT_PLUGIN_ERROR, WEBKIT_PLUGIN_ERROR_WILL_HANDLE_LOAD)) {
            return TRUE;
        }
    }
    if (web_view == NULL) {
        return TRUE;
    }
    const gchar *msg = (error != NULL && error->message != NULL) ? error->message : "";
    char *retry_uri = NULL;
    char *html = goWebViewBuildLoadFailedHTML((char *)(failing_uri != NULL ? failing_uri : ""), (char *)msg, &retry_uri);
    if (html != NULL) {
        const char *content_uri = (retry_uri != NULL && retry_uri[0] != '\0') ? retry_uri : "about:blank";
        webkit_web_view_load_alternate_html(web_view, html, content_uri, NULL);
        free(html);
    }
    if (retry_uri != NULL) {
        free(retry_uri);
    }
    return TRUE;
}

static void on_web_process_terminated(WebKitWebView *web_view,
                                      WebKitWebProcessTerminationReason reason,
                                      gpointer user_data) {
    (void)user_data;
    if (web_view == NULL || g_hibernated || reason == WEBKIT_WEB_PROCESS_TERMINATED_BY_API) {
        return;
    }
    const gchar *uri = webkit_web_view_get_uri(web_view);
    char *retry_uri = NULL;
    char *html = goWebViewBuildTerminatedHTML((char *)(uri != NULL ? uri : ""), (int)reason, &retry_uri);
    if (html != NULL) {
        const char *content_uri = (retry_uri != NULL && retry_uri[0] != '\0') ? retry_uri : "about:blank";
        webkit_web_view_load_alternate_html(web_view, html, content_uri, NULL);
        free(html);
    }
    if (retry_uri != NULL) {
        free(retry_uri);
    }
}

static void on_load_changed(WebKitWebView *web_view,
                            WebKitLoadEvent load_event,
                            gpointer user_data) {
    (void)user_data;
    if (g_hibernated || web_view == NULL) {
        return;
    }
    if (load_event == WEBKIT_LOAD_FINISHED) {
        const gchar *uri = webkit_web_view_get_uri(web_view);
        record_allowed_valid_url(uri);
        if (g_pending_scroll_restore) {
            g_pending_scroll_restore = FALSE;
            if (!is_about_or_empty_uri(uri) && (g_hibernated_scroll_x > 0 || g_hibernated_scroll_y > 0)) {
                gchar *scroll_js = g_strdup_printf(
                    "(function(){try{window.scrollTo(%d,%d);}catch(_){}})();",
                    g_hibernated_scroll_x, g_hibernated_scroll_y
                );
                if (scroll_js != NULL) {
                    webkit_web_view_evaluate_javascript(web_view, scroll_js, -1, NULL, NULL, NULL, NULL, NULL);
                    g_free(scroll_js);
                }
            }
            g_hibernated_scroll_x = 0;
            g_hibernated_scroll_y = 0;
        }
        goWebViewLoadFinished((char *)(uri != NULL ? uri : ""));
        if (!g_initial_load_done) {
            g_initial_load_done = TRUE;
            g_window_focused = (g_window != NULL) ? gtk_window_is_active(GTK_WINDOW(g_window)) : TRUE;
            update_background_timers();
        }
    }
}

static gboolean idle_eval_js(gpointer data) {
    char *js = (char *)data;
    if (!g_hibernated && g_webview != NULL && js != NULL) {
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

static gboolean idle_navigate(gpointer data) {
    char *url = (char *)data;
    if (g_hibernated || g_webview == NULL) {
        wake_from_hibernation(url);
    } else {
        cancel_background_timers();
        cancel_pending_hibernate_check();
        exit_soft_idle();
        if (url != NULL) {
            webkit_web_view_load_uri(g_webview, url);
        }
    }
    if (g_window != NULL) {
        gtk_window_deiconify(GTK_WINDOW(g_window));
        gtk_window_present(GTK_WINDOW(g_window));
    }
    free(url);
    return G_SOURCE_REMOVE;
}

static void mixtape_navigate(const char *url) {
    if (url == NULL) return;
    char *copy = strdup(url);
    if (copy == NULL) return;
    g_idle_add(idle_navigate, copy);
}

static gboolean idle_focus(gpointer data) {
    (void)data;
    if (g_hibernated || g_webview == NULL) {
        wake_from_hibernation(NULL);
    } else {
        cancel_background_timers();
        cancel_pending_hibernate_check();
        exit_soft_idle();
    }
    if (g_window != NULL) {
        gtk_window_deiconify(GTK_WINDOW(g_window));
        gtk_window_present(GTK_WINDOW(g_window));
    }
    return G_SOURCE_REMOVE;
}

static void mixtape_focus(void) {
    g_idle_add(idle_focus, NULL);
}

static gboolean idle_reload(gpointer data) {
    (void)data;
    if (g_hibernated || g_webview == NULL) {
        wake_from_hibernation(NULL);
    } else {
        cancel_background_timers();
        cancel_pending_hibernate_check();
        exit_soft_idle();
        const gchar *cur = webkit_web_view_get_uri(g_webview);
        const gchar *recovery = resolve_reload_url(cur, g_last_valid_url);
        if (recovery != NULL) {
            webkit_web_view_load_uri(g_webview, recovery);
        } else {
            webkit_web_view_reload(g_webview);
        }
    }
    if (g_window != NULL) {
        gtk_window_deiconify(GTK_WINDOW(g_window));
        gtk_window_present(GTK_WINDOW(g_window));
    }
    return G_SOURCE_REMOVE;
}

static void mixtape_reload(void) {
    g_idle_add(idle_reload, NULL);
}

static gboolean idle_close_window(gpointer data) {
    (void)data;
    cancel_all_timers();
    if (g_window != NULL) {
        gtk_widget_destroy(g_window);
        g_window = NULL;
        g_webview = NULL;
    } else {
        gtk_main_quit();
    }
    clear_last_valid_url();
    clear_hibernation_state();
    return G_SOURCE_REMOVE;
}

static void mixtape_close_window(void) {
    g_idle_add(idle_close_window, NULL);
}

static void create_and_attach_webview(void) {
    if (g_window == NULL || g_webview != NULL) {
        return;
    }

    // Configure NetworkProcess memory pressure settings once BEFORE creating any data manager or context.
    // Set strict threshold BEFORE conservative threshold because WebKit asserts conservative < strict (default strict is 0.50).
    if (!g_net_mps_initialized) {
        WebKitMemoryPressureSettings *net_mps = webkit_memory_pressure_settings_new();
        webkit_memory_pressure_settings_set_memory_limit(net_mps, 32);
        webkit_memory_pressure_settings_set_strict_threshold(net_mps, 0.80);
        webkit_memory_pressure_settings_set_conservative_threshold(net_mps, 0.60);
        webkit_memory_pressure_settings_set_poll_interval(net_mps, 30.0);
        webkit_memory_pressure_settings_set_kill_threshold(net_mps, 0.0);
        webkit_website_data_manager_set_memory_pressure_settings(net_mps);
        webkit_memory_pressure_settings_free(net_mps);
        g_net_mps_initialized = TRUE;
    }

    WebKitWebsiteDataManager *wdm = NULL;
    if (g_is_ephemeral) {
        wdm = webkit_website_data_manager_new_ephemeral();
    } else {
        const gchar *wm = (g_wm_class != NULL && g_wm_class[0] != '\0') ? g_wm_class : "mixtape-desktop";
        gchar *base_cache = g_build_filename(g_get_user_cache_dir(), wm, NULL);
        gchar *base_data = g_build_filename(g_get_user_data_dir(), wm, NULL);
        wdm = webkit_website_data_manager_new(
            "base-cache-directory", base_cache,
            "base-data-directory", base_data,
            NULL
        );
        g_free(base_cache);
        g_free(base_data);
    }

    // Configure WebProcess memory pressure settings on a dedicated custom WebKitWebContext.
    WebKitMemoryPressureSettings *web_mps = webkit_memory_pressure_settings_new();
    webkit_memory_pressure_settings_set_memory_limit(web_mps, 96);
    webkit_memory_pressure_settings_set_strict_threshold(web_mps, 0.80);
    webkit_memory_pressure_settings_set_conservative_threshold(web_mps, 0.60);
    webkit_memory_pressure_settings_set_poll_interval(web_mps, 15.0);
    webkit_memory_pressure_settings_set_kill_threshold(web_mps, 0.0);

    WebKitWebContext *web_ctx = WEBKIT_WEB_CONTEXT(g_object_new(
        WEBKIT_TYPE_WEB_CONTEXT,
        "website-data-manager", wdm,
        "memory-pressure-settings", web_mps,
        NULL
    ));
    webkit_memory_pressure_settings_free(web_mps);
    g_object_unref(wdm);

    if (web_ctx != NULL) {
        webkit_web_context_set_cache_model(web_ctx, WEBKIT_CACHE_MODEL_DOCUMENT_VIEWER);
        webkit_web_context_set_spell_checking_enabled(web_ctx, FALSE);
        if (!g_is_ephemeral && g_cookie_path != NULL && g_cookie_path[0] != '\0') {
            WebKitCookieManager *cm = webkit_web_context_get_cookie_manager(web_ctx);
            if (cm != NULL) {
                webkit_cookie_manager_set_persistent_storage(
                    cm,
                    g_cookie_path,
                    WEBKIT_COOKIE_PERSISTENT_STORAGE_SQLITE
                );
            }
        }
    }

    WebKitUserContentManager *ucm = webkit_user_content_manager_new();
    if (g_init_script != NULL && g_init_script[0] != '\0') {
        WebKitUserScript *script = webkit_user_script_new(
            g_init_script,
            WEBKIT_USER_CONTENT_INJECT_TOP_FRAME,
            WEBKIT_USER_SCRIPT_INJECT_AT_DOCUMENT_START,
            NULL,
            NULL
        );
        webkit_user_content_manager_add_script(ucm, script);
        webkit_user_script_unref(script);
    }
    if (g_local_init_script != NULL && g_local_init_script[0] != '\0') {
        WebKitUserScript *local_script = webkit_user_script_new(
            g_local_init_script,
            WEBKIT_USER_CONTENT_INJECT_TOP_FRAME,
            WEBKIT_USER_SCRIPT_INJECT_AT_DOCUMENT_START,
            NULL,
            NULL
        );
        webkit_user_content_manager_add_script(ucm, local_script);
        webkit_user_script_unref(local_script);
    }
    webkit_user_content_manager_register_script_message_handler(ucm, "mixtape");
    g_signal_connect(ucm, "script-message-received::mixtape", G_CALLBACK(on_script_message), NULL);

    WebKitWebView *webview = WEBKIT_WEB_VIEW(g_object_new(
        WEBKIT_TYPE_WEB_VIEW,
        "web-context", web_ctx,
        "user-content-manager", ucm,
        NULL
    ));
    g_object_unref(ucm);

    GdkRGBA bg;
    bg.red = g_bg_r;
    bg.green = g_bg_g;
    bg.blue = g_bg_b;
    bg.alpha = 1.0;
    webkit_web_view_set_background_color(webview, &bg);

    WebKitSettings *settings = webkit_web_view_get_settings(webview);
    if (g_user_agent != NULL && g_user_agent[0] != '\0') {
        webkit_settings_set_user_agent(settings, g_user_agent);
    }
    webkit_settings_set_enable_javascript(settings, TRUE);
    webkit_settings_set_javascript_can_open_windows_automatically(settings, FALSE);
    webkit_settings_set_enable_page_cache(settings, FALSE);

    const char *hw_accel = getenv("MIXTAPE_WEBKIT_HW_ACCEL");
    if (hw_accel == NULL || strcmp(hw_accel, "1") != 0) {
        webkit_settings_set_hardware_acceleration_policy(settings, WEBKIT_HARDWARE_ACCELERATION_POLICY_NEVER);
    }

    // Disable heavy unused WebCore subsystems while keeping standard 2D <canvas>, <video>, and <audio>.
    webkit_settings_set_enable_webgl(settings, FALSE);
    webkit_settings_set_enable_webrtc(settings, FALSE);
    webkit_settings_set_enable_encrypted_media(settings, FALSE);
    webkit_settings_set_enable_mediasource(settings, FALSE);
    webkit_settings_set_enable_media_stream(settings, FALSE);
    webkit_settings_set_enable_2d_canvas_acceleration(settings, FALSE);
    webkit_settings_set_enable_html5_database(settings, FALSE);
    webkit_settings_set_enable_webaudio(settings, FALSE);
    if (g_object_class_find_property(G_OBJECT_GET_CLASS(settings), "enable-offline-web-application-cache") != NULL) {
        g_object_set(settings, "enable-offline-web-application-cache", FALSE, NULL);
    }

    g_signal_connect(webview, "decide-policy", G_CALLBACK(on_decide_policy), NULL);
    g_signal_connect(webview, "load-changed", G_CALLBACK(on_load_changed), NULL);
    g_signal_connect(webview, "load-failed", G_CALLBACK(on_load_failed), NULL);
    g_signal_connect(webview, "web-process-terminated", G_CALLBACK(on_web_process_terminated), NULL);
    g_signal_connect(webview, "notify::is-web-process-responsive", G_CALLBACK(on_web_process_responsive_changed), NULL);

    g_web_ctx = web_ctx;
    g_webview = webview;
    gtk_container_add(GTK_CONTAINER(g_window), GTK_WIDGET(webview));
    gtk_widget_show(GTK_WIDGET(webview));
}

static int mixtape_run_gtk(const char *wm_class,
                           const char *title,
                           const char *initial_url,
                           const char *user_agent,
                           const char *init_script,
                           const char *local_init_script,
                           const char *cookie_path,
                           const char *soft_idle_enter_js,
                           const char *soft_idle_exit_js,
                           const char *hibernate_check_js,
                           int is_ephemeral,
                           int idle_secs,
                           int hibernate_secs,
                           int width,
                           int height,
                           int min_width,
                           int min_height,
                           int non_resizable,
                           int always_on_top,
                           double bg_r,
                           double bg_g,
                           double bg_b,
                           const char *bg_css) {
    g_set_prgname(wm_class);
    gdk_set_program_class(wm_class);
    if (!gtk_init_check(0, NULL)) {
        return -1;
    }

    clear_hibernation_state();
    g_wm_class = g_strdup(wm_class != NULL ? wm_class : "mixtape-desktop");
    g_user_agent = g_strdup(user_agent != NULL ? user_agent : "");
    g_init_script = g_strdup(init_script != NULL ? init_script : "");
    g_local_init_script = g_strdup(local_init_script != NULL ? local_init_script : "");
    g_cookie_path = g_strdup(cookie_path != NULL ? cookie_path : "");
    g_is_ephemeral = is_ephemeral;
    g_bg_r = bg_r;
    g_bg_g = bg_g;
    g_bg_b = bg_b;
    g_idle_secs = idle_secs;
    g_hibernate_secs = hibernate_secs;
    g_soft_idle_enter_js = g_strdup(soft_idle_enter_js != NULL ? soft_idle_enter_js : "");
    g_soft_idle_exit_js = g_strdup(soft_idle_exit_js != NULL ? soft_idle_exit_js : "");
    g_hibernate_check_js = g_strdup(hibernate_check_js != NULL ? hibernate_check_js : "");

    g_unix_signal_add(SIGTERM, on_signal_quit, NULL);
    g_unix_signal_add(SIGINT, on_signal_quit, NULL);

    GtkWidget *win = gtk_window_new(GTK_WINDOW_TOPLEVEL);
    gtk_window_set_title(GTK_WINDOW(win), title);
    gtk_window_set_default_size(GTK_WINDOW(win), width, height);
    if (non_resizable) {
        gtk_window_set_resizable(GTK_WINDOW(win), FALSE);
    }
    if (always_on_top) {
        gtk_window_set_keep_above(GTK_WINDOW(win), TRUE);
        gtk_window_set_position(GTK_WINDOW(win), GTK_WIN_POS_CENTER);
    }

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

    g_signal_connect(win, "notify::is-active", G_CALLBACK(on_window_is_active_changed), NULL);
    g_signal_connect(win, "window-state-event", G_CALLBACK(on_window_state_event), NULL);
    g_signal_connect(win, "destroy", G_CALLBACK(on_window_destroy), NULL);

    g_window = win;
    create_and_attach_webview();
    gtk_widget_show_all(win);

    if (initial_url != NULL && initial_url[0] != '\0' && g_webview != NULL) {
        record_allowed_valid_url(initial_url);
        webkit_web_view_load_uri(g_webview, initial_url);
    }

    gtk_main();
    clear_last_valid_url();
    clear_hibernation_state();
    if (g_web_ctx != NULL) {
        g_object_unref(g_web_ctx);
        g_web_ctx = NULL;
    }
    return 0;
}

static char *mixtape_test_get_last_valid_url(void) {
    if (g_last_valid_url == NULL) {
        return NULL;
    }
    return strdup(g_last_valid_url);
}

static char *mixtape_test_resolve_reload_url(const char *current_uri) {
    const gchar *res = resolve_reload_url(current_uri, g_last_valid_url);
    if (res == NULL) {
        return NULL;
    }
    return strdup(res);
}

static int mixtape_test_watchdog_allow(long long now_usec) {
    return watchdog_allow_auto_recovery((gint64)now_usec) ? 1 : 0;
}

static void mixtape_test_watchdog_reset(void) {
    watchdog_reset_history();
}
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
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
	dispatchIPC(cfg, rawMsg, uri, "", false, evalJS)
}

//export goWebViewDecideNavigation
func goWebViewDecideNavigation(rawURI *C.char, isNewWindow C.int) C.int {
	uriStr := C.GoString(rawURI)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	return C.int(decideNavigation(cfg, uriStr, isNewWindow != 0))
}

//export goWebViewDecideLinuxNavigation
func goWebViewDecideLinuxNavigation(rawURI *C.char, navType C.int, isUserGesture C.int, isRedirect C.int) C.int {
	uriStr := C.GoString(rawURI)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	return C.int(decideLinuxNavigationAction(cfg, uriStr, int(navType), isUserGesture != 0, isRedirect != 0))
}

//export goWebViewDecideMainFrameResponse
func goWebViewDecideMainFrameResponse(rawURI *C.char) C.int {
	uriStr := C.GoString(rawURI)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	return C.int(decideMainFrameResponse(cfg, uriStr))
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

//export goWebViewOnWindowIdle
func goWebViewOnWindowIdle(idle C.int) {
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if cfg != nil && cfg.OnWindowIdle != nil {
		go cfg.OnWindowIdle(idle != 0)
	}
}

//export goWebViewIsAllowedRestoreURL
func goWebViewIsAllowedRestoreURL(rawURI *C.char) C.int {
	if rawURI == nil {
		return 0
	}
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if _, ok := validateHibernateRestoreURL(cfg, C.GoString(rawURI)); ok {
		return 1
	}
	return 0
}

//export goWebViewParseHibernateCheck
func goWebViewParseHibernateCheck(jsonStr *C.char, nativeURL *C.char, lastValidURL *C.char, outURL **C.char, outScrollX *C.int, outScrollY *C.int) C.int {
	raw := C.GoString(jsonStr)
	nativeURI := ""
	if nativeURL != nil {
		nativeURI = C.GoString(nativeURL)
	}
	fallbackURI := ""
	if lastValidURL != nil {
		fallbackURI = C.GoString(lastValidURL)
	}
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	pageURL, sx, sy, ok := resolveHibernateCheck(cfg, raw, nativeURI, fallbackURI)
	if !ok || pageURL == "" {
		return 0
	}
	if outURL != nil {
		*outURL = C.CString(pageURL)
	}
	if outScrollX != nil {
		*outScrollX = C.int(sx)
	}
	if outScrollY != nil {
		*outScrollY = C.int(sy)
	}
	return 1
}

//export goWebViewFreeOSMemory
func goWebViewFreeOSMemory() {
	go func() {
		runtime.GC()
		debug.FreeOSMemory()
	}()
}

//export goWebViewBuildLoadFailedHTML
func goWebViewBuildLoadFailedHTML(failingURI *C.char, errMsg *C.char, outRetryURI **C.char) *C.char {
	uriStr := C.GoString(failingURI)
	msgStr := C.GoString(errMsg)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	htmlDoc, retryURI, ok := buildLoadFailedErrorPage(cfg, uriStr, msgStr)
	if !ok {
		return nil
	}
	if outRetryURI != nil {
		*outRetryURI = C.CString(retryURI)
	}
	return C.CString(htmlDoc)
}

//export goWebViewBuildTerminatedHTML
func goWebViewBuildTerminatedHTML(currentURI *C.char, reason C.int, outRetryURI **C.char) *C.char {
	uriStr := C.GoString(currentURI)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	htmlDoc, retryURI, ok := buildTerminatedErrorPage(cfg, uriStr, int(reason))
	if !ok {
		return nil
	}
	if outRetryURI != nil {
		*outRetryURI = C.CString(retryURI)
	}
	return C.CString(htmlDoc)
}

// prepareCookiePath prepares the persistent SQLite cookie jar path for policy.ModeHub only.
// For ModeMain and ModePasskeyPrompt it returns ("", nil) so no persistent cookie jar is attached.
// It creates the directory with mode 0700, refuses symlinks on both the directory and cookies.sqlite
// (and SQLite sidecars if present), and ensures cookies.sqlite is a regular file with mode 0600.
func prepareCookiePath(mode policy.WindowMode, cookieDirOverride string) (string, error) {
	if mode != policy.ModeHub {
		return "", nil
	}

	var dir string
	if override := strings.TrimSpace(cookieDirOverride); override != "" {
		if !filepath.IsAbs(override) {
			return "", fmt.Errorf("refusing non-absolute cookie directory %q", override)
		}
		dir = filepath.Clean(override)
	} else if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		dir = filepath.Join(filepath.Clean(xdg), policy.StartupWMClass)
	} else {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" || !filepath.IsAbs(home) {
			return "", fmt.Errorf("resolve home directory for cookie storage: %w", err)
		}
		dir = filepath.Join(filepath.Clean(home), ".local", "share", policy.StartupWMClass)
	}

	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("refusing cookie directory %s: symlink or non-directory", dir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect cookie directory %s: %w", dir, err)
	} else {
		if mkParentErr := os.MkdirAll(filepath.Dir(dir), 0o700); mkParentErr != nil {
			return "", fmt.Errorf("create parent cookie directory: %w", mkParentErr)
		}
		if mkErr := os.Mkdir(dir, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return "", fmt.Errorf("create cookie directory %s: %w", dir, mkErr)
		}
	}

	dirFD, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("open cookie directory %s safely: %w", dir, err)
	}
	dirClosed := false
	defer func() {
		if !dirClosed {
			if closeErr := syscall.Close(dirFD); closeErr != nil {
				_ = closeErr
			}
		}
	}()

	if chmodErr := syscall.Fchmod(dirFD, 0o700); chmodErr != nil {
		return "", fmt.Errorf("chmod cookie directory %s to 0700: %w", dir, chmodErr)
	}

	for _, sidecar := range []string{"cookies.sqlite-wal", "cookies.sqlite-shm", "cookies.sqlite-journal"} {
		sfd, sErr := syscall.Openat(dirFD, sidecar, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if errors.Is(sErr, syscall.ENOENT) {
			continue
		}
		if sErr != nil {
			return "", fmt.Errorf("open cookie sidecar %s safely: %w", filepath.Join(dir, sidecar), sErr)
		}
		var sst syscall.Stat_t
		fstatErr := syscall.Fstat(sfd, &sst)
		closeErr := syscall.Close(sfd)
		if fstatErr != nil {
			return "", fmt.Errorf("fstat cookie sidecar %s: %w", filepath.Join(dir, sidecar), fstatErr)
		}
		if (sst.Mode & syscall.S_IFMT) != syscall.S_IFREG {
			return "", fmt.Errorf("refusing cookie file %s: non-regular file", filepath.Join(dir, sidecar))
		}
		if closeErr != nil {
			return "", fmt.Errorf("close cookie sidecar %s: %w", filepath.Join(dir, sidecar), closeErr)
		}
	}

	cookiePath := filepath.Join(dir, "cookies.sqlite")
	fd, err := syscall.Openat(dirFD, "cookies.sqlite", syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return "", fmt.Errorf("open cookie jar %s safely: %w", cookiePath, err)
	}
	var st syscall.Stat_t
	if fstatErr := syscall.Fstat(fd, &st); fstatErr != nil {
		if closeErr := syscall.Close(fd); closeErr != nil {
			return "", fmt.Errorf("fstat cookie jar %s: %w (close: %w)", cookiePath, fstatErr, closeErr)
		}
		return "", fmt.Errorf("fstat cookie jar %s: %w", cookiePath, fstatErr)
	}
	if (st.Mode & syscall.S_IFMT) != syscall.S_IFREG {
		if closeErr := syscall.Close(fd); closeErr != nil {
			return "", fmt.Errorf("refusing non-regular cookie jar %s (close: %w)", cookiePath, closeErr)
		}
		return "", fmt.Errorf("refusing non-regular cookie jar %s", cookiePath)
	}
	if fchmodErr := syscall.Fchmod(fd, 0o600); fchmodErr != nil {
		if closeErr := syscall.Close(fd); closeErr != nil {
			return "", fmt.Errorf("chmod cookie jar %s to 0600: %w (close: %w)", cookiePath, fchmodErr, closeErr)
		}
		return "", fmt.Errorf("chmod cookie jar %s to 0600: %w", cookiePath, fchmodErr)
	}
	if closeErr := syscall.Close(fd); closeErr != nil {
		return "", fmt.Errorf("close cookie jar %s: %w", cookiePath, closeErr)
	}

	dirClosed = true
	if closeErr := syscall.Close(dirFD); closeErr != nil {
		return "", fmt.Errorf("close cookie directory %s: %w", dir, closeErr)
	}

	return cookiePath, nil
}

func evalJS(js string) {
	cJS := C.CString(js)
	defer C.free(unsafe.Pointer(cJS))
	C.mixtape_eval_js(cJS)
}

// Eval evaluates js asynchronously on the main GTK thread inside the active WebView.
func Eval(js string) {
	evalJS(js)
}

// Navigate loads rawURL in-place and focuses the active WebView window.
func Navigate(rawURL string) {
	cURL := C.CString(rawURL)
	defer C.free(unsafe.Pointer(cURL))
	C.mixtape_navigate(cURL)
}

// Focus raises and focuses the active WebView window.
func Focus() {
	C.mixtape_focus()
}

// Reload reloads the active WebView document and focuses the window.
func Reload() {
	C.mixtape_reload()
}

// Close requests a clean window close from any goroutine.
func Close() {
	C.mixtape_close_window()
}

func testRecordLastValidURL(uri string) {
	cURI := C.CString(uri)
	defer C.free(unsafe.Pointer(cURI))
	C.record_last_valid_url(cURI)
}

func testClearLastValidURL() {
	C.clear_last_valid_url()
}

func testGetLastValidURL() string {
	cRes := C.mixtape_test_get_last_valid_url()
	if cRes == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(cRes))
	return C.GoString(cRes)
}

func testResolveReloadURL(currentURI string) string {
	cCur := C.CString(currentURI)
	defer C.free(unsafe.Pointer(cCur))
	cRes := C.mixtape_test_resolve_reload_url(cCur)
	if cRes == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(cRes))
	return C.GoString(cRes)
}

func testWatchdogAllow(nowUsec int64) bool {
	return C.mixtape_test_watchdog_allow(C.longlong(nowUsec)) != 0
}

func testWatchdogReset() {
	C.mixtape_test_watchdog_reset()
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

	mode := cfg.effectiveMode()
	cookiePath, err := prepareCookiePath(mode, cfg.CookieDir)
	if err != nil {
		return err
	}

	idleSecs, hibernateSecs := resolveHibernationTimeouts(mode, os.Getenv)
	isEphemeral := 0
	if mode != policy.ModeHub {
		isEphemeral = 1
	}

	cWM := C.CString(policy.StartupWMClass)
	cTitle := C.CString(cfg.Title)
	cURL := C.CString(cfg.InitialURL)
	cUA := C.CString(cfg.UserAgent)
	cScript := C.CString(cfg.InitScript)
	cLocalScript := C.CString(cfg.LocalInitScript)
	cCookiePath := C.CString(cookiePath)
	cSoftIdleEnter := C.CString(softIdleEnterJS)
	cSoftIdleExit := C.CString(softIdleExitJS)
	cHibernateCheck := C.CString(hibernateCheckJS)
	cCSS := C.CString(bgCSS)
	defer C.free(unsafe.Pointer(cWM))
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cURL))
	defer C.free(unsafe.Pointer(cUA))
	defer C.free(unsafe.Pointer(cScript))
	defer C.free(unsafe.Pointer(cLocalScript))
	defer C.free(unsafe.Pointer(cCookiePath))
	defer C.free(unsafe.Pointer(cSoftIdleEnter))
	defer C.free(unsafe.Pointer(cSoftIdleExit))
	defer C.free(unsafe.Pointer(cHibernateCheck))
	defer C.free(unsafe.Pointer(cCSS))

	nonRes := 0
	if cfg.NonResizable {
		nonRes = 1
	}
	topMost := 0
	if cfg.AlwaysOnTop {
		topMost = 1
	}

	rc := C.mixtape_run_gtk(
		cWM, cTitle, cURL, cUA, cScript, cLocalScript, cCookiePath,
		cSoftIdleEnter, cSoftIdleExit, cHibernateCheck,
		C.int(isEphemeral), C.int(idleSecs), C.int(hibernateSecs),
		C.int(cfg.Width), C.int(cfg.Height),
		C.int(cfg.MinWidth), C.int(cfg.MinHeight),
		C.int(nonRes), C.int(topMost),
		C.double(bgR), C.double(bgG), C.double(bgB),
		cCSS,
	)
	if rc != 0 {
		return errors.New("GTK display initialization failed (no Wayland/X11/Broadway display available)")
	}
	return nil
}
