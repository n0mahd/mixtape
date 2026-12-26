//go:build linux && cgo

package webview

/*
#cgo pkg-config: gtk+-3.0

#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <signal.h>
#include <gtk/gtk.h>
#include <gdk/gdkkeysyms.h>
#include <glib-unix.h>

extern int goPasskeyPromptSubmit(char *pinPtr, int pinLen, char *confirmPtr, int confirmLen, char **outErr, int *outFocus);

static GtkWidget *g_prompt_window        = NULL;
static GtkWidget *g_prompt_pin_entry     = NULL;
static GtkWidget *g_prompt_confirm_entry = NULL;
static GtkWidget *g_prompt_error_label   = NULL;
static GtkWidget *g_prompt_cancel_btn    = NULL;
static GtkWidget *g_prompt_submit_btn    = NULL;
static gboolean   g_prompt_busy          = FALSE;
static gboolean   g_prompt_closing       = FALSE;
static gboolean   g_prompt_force_close   = FALSE;
static uint64_t   g_prompt_gen           = 0;

static void prompt_volatile_zero(void *ptr, size_t len) {
    if (ptr == NULL || len == 0) {
        return;
    }
    volatile unsigned char *p = (volatile unsigned char *)ptr;
    while (len--) {
        *p++ = 0;
    }
}

static void prompt_wipe_entry(GtkWidget *entry) {
    if (entry == NULL || !GTK_IS_ENTRY(entry)) {
        return;
    }
    GtkEntryBuffer *buf = gtk_entry_get_buffer(GTK_ENTRY(entry));
    if (buf != NULL) {
        gsize nbytes = gtk_entry_buffer_get_bytes(buf);
        if (nbytes > 0) {
            if (nbytes > (gsize)G_MAXINT - 1) {
                nbytes = (gsize)G_MAXINT - 1;
            }
            gchar *overwrite = (gchar *)g_malloc(nbytes + 1);
            if (overwrite != NULL) {
                memset(overwrite, '0', nbytes);
                overwrite[nbytes] = '\0';
                gtk_entry_buffer_set_text(buf, overwrite, (gint)nbytes);
                prompt_volatile_zero(overwrite, nbytes);
                g_free(overwrite);
            }
            gtk_entry_buffer_delete_text(buf, 0, -1);
        }
    }
    gtk_entry_set_text(GTK_ENTRY(entry), "");
}

static void prompt_wipe_all_entries(void) {
    prompt_wipe_entry(g_prompt_pin_entry);
    prompt_wipe_entry(g_prompt_confirm_entry);
}

static void prompt_show_error(const char *msg) {
    if (g_prompt_error_label == NULL) {
        return;
    }
    if (msg == NULL || msg[0] == '\0') {
        gtk_label_set_text(GTK_LABEL(g_prompt_error_label), "");
        gtk_widget_hide(g_prompt_error_label);
        return;
    }
    gtk_label_set_text(GTK_LABEL(g_prompt_error_label), msg);
    gtk_widget_show(g_prompt_error_label);
}

static void prompt_set_buttons_sensitive(gboolean sensitive) {
    if (g_prompt_submit_btn != NULL) {
        gtk_widget_set_sensitive(g_prompt_submit_btn, sensitive);
    }
    if (g_prompt_cancel_btn != NULL) {
        gtk_widget_set_sensitive(g_prompt_cancel_btn, sensitive);
    }
}

static void prompt_request_destroy(void) {
    if (g_prompt_closing) {
        return;
    }
    g_prompt_closing = TRUE;
    prompt_wipe_all_entries();
    if (g_prompt_window != NULL) {
        GtkWidget *win = g_prompt_window;
        g_prompt_window = NULL;
        gtk_widget_destroy(win);
    } else if (gtk_main_level() > 0) {
        gtk_main_quit();
    }
}

static void on_prompt_destroy(GtkWidget *widget, gpointer user_data) {
    (void)widget;
    (void)user_data;
    prompt_wipe_all_entries();
    g_prompt_window = NULL;
    g_prompt_pin_entry = NULL;
    g_prompt_confirm_entry = NULL;
    g_prompt_error_label = NULL;
    g_prompt_cancel_btn = NULL;
    g_prompt_submit_btn = NULL;
    g_prompt_busy = FALSE;
    g_prompt_closing = TRUE;
    if (gtk_main_level() > 0) {
        gtk_main_quit();
    }
}

static gboolean on_prompt_delete_event(GtkWidget *widget, GdkEvent *event, gpointer user_data) {
    (void)widget;
    (void)event;
    (void)user_data;
    if (g_prompt_busy && !g_prompt_force_close) {
        return TRUE;
    }
    return FALSE;
}

static gboolean on_prompt_signal_quit(gpointer user_data) {
    if (user_data != NULL) {
        *(guint *)user_data = 0;
    }
    g_prompt_force_close = TRUE;
    prompt_request_destroy();
    return G_SOURCE_REMOVE;
}

static void on_prompt_cancel_clicked(GtkWidget *widget, gpointer user_data) {
    (void)widget;
    (void)user_data;
    if (g_prompt_busy) {
        return;
    }
    prompt_request_destroy();
}

static gboolean on_prompt_key_press(GtkWidget *widget, GdkEventKey *event, gpointer user_data) {
    (void)widget;
    (void)user_data;
    if (event != NULL && event->keyval == GDK_KEY_Escape) {
        if (!g_prompt_busy) {
            prompt_request_destroy();
        }
        return TRUE;
    }
    return FALSE;
}

static void on_prompt_submit_triggered(GtkWidget *widget, gpointer user_data) {
    (void)widget;
    (void)user_data;
    if (g_prompt_busy || g_prompt_closing || g_prompt_pin_entry == NULL) {
        return;
    }
    prompt_show_error(NULL);

    GtkEntryBuffer *pin_buf = gtk_entry_get_buffer(GTK_ENTRY(g_prompt_pin_entry));
    const gchar *pin_raw = pin_buf != NULL ? gtk_entry_buffer_get_text(pin_buf) : "";
    gsize pin_len = pin_buf != NULL ? gtk_entry_buffer_get_bytes(pin_buf) : 0;
    char *pin_copy = (char *)malloc(pin_len + 1);
    if (pin_copy == NULL) {
        prompt_show_error("Out of memory.");
        return;
    }
    if (pin_len > 0 && pin_raw != NULL) {
        memcpy(pin_copy, pin_raw, pin_len);
    }
    pin_copy[pin_len] = '\0';

    char *confirm_copy = NULL;
    gsize confirm_len = 0;
    if (g_prompt_confirm_entry != NULL) {
        GtkEntryBuffer *c_buf = gtk_entry_get_buffer(GTK_ENTRY(g_prompt_confirm_entry));
        const gchar *c_raw = c_buf != NULL ? gtk_entry_buffer_get_text(c_buf) : "";
        confirm_len = c_buf != NULL ? gtk_entry_buffer_get_bytes(c_buf) : 0;
        confirm_copy = (char *)malloc(confirm_len + 1);
        if (confirm_copy == NULL) {
            prompt_volatile_zero(pin_copy, pin_len + 1);
            free(pin_copy);
            prompt_show_error("Out of memory.");
            return;
        }
        if (confirm_len > 0 && c_raw != NULL) {
            memcpy(confirm_copy, c_raw, confirm_len);
        }
        confirm_copy[confirm_len] = '\0';
    }

    char *err_msg = NULL;
    int focus_target = 0;
    g_prompt_busy = TRUE;
    prompt_set_buttons_sensitive(FALSE);

    int started = goPasskeyPromptSubmit(
        pin_copy, (int)pin_len,
        confirm_copy, (int)confirm_len,
        &err_msg, &focus_target
    );

    prompt_volatile_zero(pin_copy, pin_len + 1);
    free(pin_copy);
    if (confirm_copy != NULL) {
        prompt_volatile_zero(confirm_copy, confirm_len + 1);
        free(confirm_copy);
    }

    if (!started) {
        g_prompt_busy = FALSE;
        prompt_set_buttons_sensitive(TRUE);
        if (err_msg != NULL) {
            prompt_show_error(err_msg);
            free(err_msg);
        }
        if (focus_target == 2 && g_prompt_confirm_entry != NULL) {
            gtk_widget_grab_focus(g_prompt_confirm_entry);
        } else if (g_prompt_pin_entry != NULL) {
            gtk_widget_grab_focus(g_prompt_pin_entry);
        }
    } else if (err_msg != NULL) {
        free(err_msg);
    }
}

typedef struct {
    int      ok;
    char    *err_msg;
    uint64_t gen;
} prompt_submit_result_t;

static gboolean idle_prompt_submit_done(gpointer data) {
    prompt_submit_result_t *res = (prompt_submit_result_t *)data;
    if (res == NULL) {
        return G_SOURCE_REMOVE;
    }
    if (res->gen == g_prompt_gen) {
        if (res->ok) {
            g_prompt_busy = FALSE;
            g_prompt_force_close = TRUE;
            prompt_request_destroy();
        } else if (!g_prompt_closing) {
            g_prompt_busy = FALSE;
            prompt_set_buttons_sensitive(TRUE);
            prompt_show_error(res->err_msg != NULL ? res->err_msg : "Unlock failed.");
            if (g_prompt_pin_entry != NULL) {
                gtk_widget_grab_focus(g_prompt_pin_entry);
            }
        }
    }
    if (res->err_msg != NULL) {
        free(res->err_msg);
    }
    free(res);
    return G_SOURCE_REMOVE;
}

static void mixtape_prompt_gtk_submit_done(int ok, const char *err_msg, uint64_t gen) {
    prompt_submit_result_t *res = (prompt_submit_result_t *)malloc(sizeof(prompt_submit_result_t));
    if (res == NULL) {
        return;
    }
    res->ok = ok;
    res->err_msg = (err_msg != NULL && err_msg[0] != '\0') ? strdup(err_msg) : NULL;
    res->gen = gen;
    g_idle_add(idle_prompt_submit_done, res);
}

static gboolean idle_prompt_focus(gpointer data) {
    (void)data;
    if (g_prompt_window != NULL && !g_prompt_closing) {
        gtk_window_present(GTK_WINDOW(g_prompt_window));
    }
    return G_SOURCE_REMOVE;
}

static void mixtape_prompt_gtk_focus(void) {
    g_idle_add(idle_prompt_focus, NULL);
}

static gboolean idle_prompt_close(gpointer data) {
    (void)data;
    g_prompt_force_close = TRUE;
    prompt_request_destroy();
    return G_SOURCE_REMOVE;
}

static void mixtape_prompt_gtk_close(void) {
    g_idle_add(idle_prompt_close, NULL);
}

static int mixtape_run_passkey_prompt_gtk(const char *wm_class,
                                          const char *window_title,
                                          const char *heading,
                                          const char *lede,
                                          const char *origin_line,
                                          const char *pin_label,
                                          const char *confirm_label,
                                          int show_confirm,
                                          const char *submit_label,
                                          const char *cancel_label,
                                          const char *helper_hint,
                                          const char *initial_error,
                                          const char *css_text,
                                          int dark_mode,
                                          int width,
                                          int height,
                                          int min_width,
                                          int min_height,
                                          int non_resizable,
                                          int always_on_top,
                                          uint64_t gen) {
    g_set_prgname(wm_class);
    gdk_set_program_class(wm_class);
    if (!gtk_init_check(0, NULL)) {
        return -1;
    }

    GtkSettings *settings = gtk_settings_get_default();
    if (settings != NULL) {
        g_object_set(settings, "gtk-application-prefer-dark-theme", dark_mode ? TRUE : FALSE, NULL);
    }

    g_prompt_busy = FALSE;
    g_prompt_closing = FALSE;
    g_prompt_force_close = FALSE;
    g_prompt_gen = gen;
    g_prompt_window = NULL;
    g_prompt_pin_entry = NULL;
    g_prompt_confirm_entry = NULL;
    g_prompt_error_label = NULL;
    g_prompt_cancel_btn = NULL;
    g_prompt_submit_btn = NULL;

    guint sigterm_id = 0;
    guint sigint_id = 0;
    sigterm_id = g_unix_signal_add(SIGTERM, on_prompt_signal_quit, &sigterm_id);
    sigint_id = g_unix_signal_add(SIGINT, on_prompt_signal_quit, &sigint_id);

    GtkCssProvider *provider = NULL;
    GdkScreen *screen = gdk_screen_get_default();
    if (css_text != NULL && css_text[0] != '\0' && screen != NULL) {
        provider = gtk_css_provider_new();
        gtk_css_provider_load_from_data(provider, css_text, -1, NULL);
        gtk_style_context_add_provider_for_screen(
            screen,
            GTK_STYLE_PROVIDER(provider),
            GTK_STYLE_PROVIDER_PRIORITY_APPLICATION
        );
    }

    GtkWidget *win = gtk_window_new(GTK_WINDOW_TOPLEVEL);
    gtk_style_context_add_class(gtk_widget_get_style_context(win), "mxtp-prompt-win");
    gtk_window_set_title(GTK_WINDOW(win), window_title);
    gtk_window_set_default_size(GTK_WINDOW(win), width, height);
    gtk_window_set_position(GTK_WINDOW(win), GTK_WIN_POS_CENTER);
    if (non_resizable) {
        gtk_window_set_resizable(GTK_WINDOW(win), FALSE);
    }
    if (always_on_top) {
        gtk_window_set_keep_above(GTK_WINDOW(win), TRUE);
    }

    GdkGeometry geom;
    memset(&geom, 0, sizeof(geom));
    geom.min_width = min_width;
    geom.min_height = min_height;
    gtk_window_set_geometry_hints(GTK_WINDOW(win), NULL, &geom, GDK_HINT_MIN_SIZE);

    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_container_add(GTK_CONTAINER(win), root);

    GtkWidget *trim = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 0);
    gtk_style_context_add_class(gtk_widget_get_style_context(trim), "mxtp-trim");
    gtk_widget_set_size_request(trim, -1, 3);
    gtk_box_pack_start(GTK_BOX(root), trim, FALSE, FALSE, 0);

    GtkWidget *head = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_style_context_add_class(gtk_widget_get_style_context(head), "mxtp-head");
    GtkWidget *title_lbl = gtk_label_new(heading);
    gtk_style_context_add_class(gtk_widget_get_style_context(title_lbl), "mxtp-title");
    gtk_label_set_xalign(GTK_LABEL(title_lbl), 0.0);
    gtk_label_set_line_wrap(GTK_LABEL(title_lbl), TRUE);
    gtk_box_pack_start(GTK_BOX(head), title_lbl, TRUE, TRUE, 0);
    gtk_box_pack_start(GTK_BOX(root), head, FALSE, FALSE, 0);

    GtkWidget *body = gtk_box_new(GTK_ORIENTATION_VERTICAL, 10);
    gtk_style_context_add_class(gtk_widget_get_style_context(body), "mxtp-body");
    gtk_box_pack_start(GTK_BOX(root), body, TRUE, TRUE, 0);

    GtkWidget *lede_lbl = gtk_label_new(lede);
    gtk_style_context_add_class(gtk_widget_get_style_context(lede_lbl), "mxtp-muted");
    gtk_label_set_xalign(GTK_LABEL(lede_lbl), 0.0);
    gtk_label_set_line_wrap(GTK_LABEL(lede_lbl), TRUE);
    gtk_label_set_max_width_chars(GTK_LABEL(lede_lbl), 46);
    gtk_box_pack_start(GTK_BOX(body), lede_lbl, FALSE, FALSE, 0);

    if (origin_line != NULL && origin_line[0] != '\0') {
        GtkWidget *origin_lbl = gtk_label_new(origin_line);
        gtk_style_context_add_class(gtk_widget_get_style_context(origin_lbl), "mxtp-mono");
        gtk_label_set_xalign(GTK_LABEL(origin_lbl), 0.0);
        gtk_label_set_line_wrap(GTK_LABEL(origin_lbl), TRUE);
        gtk_label_set_line_wrap_mode(GTK_LABEL(origin_lbl), PANGO_WRAP_WORD_CHAR);
        gtk_label_set_max_width_chars(GTK_LABEL(origin_lbl), 48);
        gtk_box_pack_start(GTK_BOX(body), origin_lbl, FALSE, FALSE, 0);
    }

    GtkWidget *pin_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 5);
    GtkWidget *pin_lbl = gtk_label_new(pin_label);
    gtk_style_context_add_class(gtk_widget_get_style_context(pin_lbl), "mxtp-field-label");
    gtk_label_set_xalign(GTK_LABEL(pin_lbl), 0.0);
    gtk_box_pack_start(GTK_BOX(pin_box), pin_lbl, FALSE, FALSE, 0);

    GtkWidget *pin_entry = gtk_entry_new();
    gtk_style_context_add_class(gtk_widget_get_style_context(pin_entry), "mxtp-entry");
    gtk_entry_set_visibility(GTK_ENTRY(pin_entry), FALSE);
    gtk_entry_set_input_purpose(GTK_ENTRY(pin_entry), GTK_INPUT_PURPOSE_PASSWORD);
    gtk_entry_set_activates_default(GTK_ENTRY(pin_entry), TRUE);
    gtk_box_pack_start(GTK_BOX(pin_box), pin_entry, FALSE, FALSE, 0);
    gtk_box_pack_start(GTK_BOX(body), pin_box, FALSE, FALSE, 0);

    GtkWidget *confirm_entry = NULL;
    if (show_confirm) {
        GtkWidget *c_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 5);
        GtkWidget *c_lbl = gtk_label_new(confirm_label);
        gtk_style_context_add_class(gtk_widget_get_style_context(c_lbl), "mxtp-field-label");
        gtk_label_set_xalign(GTK_LABEL(c_lbl), 0.0);
        gtk_box_pack_start(GTK_BOX(c_box), c_lbl, FALSE, FALSE, 0);

        confirm_entry = gtk_entry_new();
        gtk_style_context_add_class(gtk_widget_get_style_context(confirm_entry), "mxtp-entry");
        gtk_entry_set_visibility(GTK_ENTRY(confirm_entry), FALSE);
        gtk_entry_set_input_purpose(GTK_ENTRY(confirm_entry), GTK_INPUT_PURPOSE_PASSWORD);
        gtk_entry_set_activates_default(GTK_ENTRY(confirm_entry), TRUE);
        gtk_box_pack_start(GTK_BOX(c_box), confirm_entry, FALSE, FALSE, 0);
        gtk_box_pack_start(GTK_BOX(body), c_box, FALSE, FALSE, 0);
    }

    GtkWidget *err_lbl = gtk_label_new("");
    gtk_style_context_add_class(gtk_widget_get_style_context(err_lbl), "mxtp-error");
    gtk_label_set_xalign(GTK_LABEL(err_lbl), 0.0);
    gtk_label_set_line_wrap(GTK_LABEL(err_lbl), TRUE);
    gtk_label_set_max_width_chars(GTK_LABEL(err_lbl), 46);
    gtk_widget_set_no_show_all(err_lbl, TRUE);
    gtk_box_pack_start(GTK_BOX(body), err_lbl, FALSE, FALSE, 0);

    if (helper_hint != NULL && helper_hint[0] != '\0') {
        GtkWidget *hint_lbl = gtk_label_new(helper_hint);
        gtk_style_context_add_class(gtk_widget_get_style_context(hint_lbl), "mxtp-muted");
        gtk_style_context_add_class(gtk_widget_get_style_context(hint_lbl), "mxtp-hint");
        gtk_label_set_xalign(GTK_LABEL(hint_lbl), 0.0);
        gtk_label_set_line_wrap(GTK_LABEL(hint_lbl), TRUE);
        gtk_label_set_max_width_chars(GTK_LABEL(hint_lbl), 46);
        gtk_box_pack_start(GTK_BOX(body), hint_lbl, FALSE, FALSE, 0);
    }

    GtkWidget *spacer = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_box_pack_start(GTK_BOX(body), spacer, TRUE, TRUE, 0);

    GtkWidget *actions = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(actions, GTK_ALIGN_END);

    GtkWidget *cancel_btn = gtk_button_new_with_label(cancel_label);
    gtk_style_context_add_class(gtk_widget_get_style_context(cancel_btn), "mxtp-btn");
    g_signal_connect(cancel_btn, "clicked", G_CALLBACK(on_prompt_cancel_clicked), NULL);
    gtk_box_pack_start(GTK_BOX(actions), cancel_btn, FALSE, FALSE, 0);

    GtkWidget *submit_btn = gtk_button_new_with_label(submit_label);
    gtk_style_context_add_class(gtk_widget_get_style_context(submit_btn), "mxtp-btn");
    gtk_style_context_add_class(gtk_widget_get_style_context(submit_btn), "mxtp-btn-primary");
    gtk_widget_set_can_default(submit_btn, TRUE);
    g_signal_connect(submit_btn, "clicked", G_CALLBACK(on_prompt_submit_triggered), NULL);
    gtk_box_pack_start(GTK_BOX(actions), submit_btn, FALSE, FALSE, 0);

    gtk_box_pack_start(GTK_BOX(body), actions, FALSE, FALSE, 0);

    g_prompt_window = win;
    g_prompt_pin_entry = pin_entry;
    g_prompt_confirm_entry = confirm_entry;
    g_prompt_error_label = err_lbl;
    g_prompt_cancel_btn = cancel_btn;
    g_prompt_submit_btn = submit_btn;

    g_signal_connect(win, "delete-event", G_CALLBACK(on_prompt_delete_event), NULL);
    g_signal_connect(win, "key-press-event", G_CALLBACK(on_prompt_key_press), NULL);
    g_signal_connect(win, "destroy", G_CALLBACK(on_prompt_destroy), NULL);

    gtk_window_set_default(GTK_WINDOW(win), submit_btn);
    gtk_widget_show_all(win);
    if (initial_error != NULL && initial_error[0] != '\0') {
        prompt_show_error(initial_error);
    }
    gtk_widget_grab_focus(pin_entry);

    gtk_main();

    if (sigterm_id != 0) {
        g_source_remove(sigterm_id);
        sigterm_id = 0;
    }
    if (sigint_id != 0) {
        g_source_remove(sigint_id);
        sigint_id = 0;
    }
    g_prompt_gen = 0;
    prompt_wipe_all_entries();
    if (provider != NULL && screen != NULL) {
        gtk_style_context_remove_provider_for_screen(screen, GTK_STYLE_PROVIDER(provider));
        g_object_unref(provider);
    }
    return 0;
}
*/
import "C"

import (
	"errors"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

const (
	promptCSSLight = `
.mxtp-prompt-win {
  background-color: #F5F2EB;
  color: #17171A;
  font-family: Inter, system-ui, sans-serif;
  font-size: 13.5px;
}
.mxtp-trim {
  background-image: linear-gradient(to right, #FF4436 0%, #FF4436 20%, #FF8A1F 20%, #FF8A1F 40%, #FFB800 40%, #FFB800 60%, #3DBE7A 60%, #3DBE7A 80%, #3EC6E0 80%, #3EC6E0 100%);
}
.mxtp-head {
  background-color: #FAF7F0;
  border-bottom: 1px solid #E4E0D7;
  padding: 13px 18px;
}
.mxtp-title {
  color: #17171A;
  font-weight: 600;
  font-size: 14.5px;
}
.mxtp-body {
  background-color: #FFFFFF;
  padding: 16px 18px 18px 18px;
}
.mxtp-muted {
  color: #5C5866;
  font-size: 13px;
}
.mxtp-hint {
  font-size: 12px;
}
.mxtp-mono {
  color: #17171A;
  font-family: monospace;
  font-size: 12px;
}
.mxtp-field-label {
  color: #3B3842;
  font-weight: 500;
  font-size: 12.5px;
}
.mxtp-entry {
  background-color: #FFFFFF;
  color: #17171A;
  border: 1px solid #CFCAC0;
  border-radius: 6px;
  padding: 7px 10px;
  font-family: monospace;
  font-size: 13px;
}
.mxtp-entry:focus {
  border-color: #1A6F82;
}
.mxtp-error {
  background-color: rgba(186, 42, 32, 0.09);
  color: #BA2A20;
  border-radius: 6px;
  padding: 8px 10px;
  font-size: 12.5px;
}
.mxtp-btn {
  background-image: none;
  background-color: #FFFFFF;
  color: #17171A;
  border: 1px solid #E4E0D7;
  border-radius: 6px;
  padding: 7px 14px;
  font-weight: 500;
  font-size: 13px;
}
.mxtp-btn:hover {
  background-color: #FAF7F0;
  border-color: #CFCAC0;
}
.mxtp-btn-primary {
  background-image: none;
  background-color: #17171A;
  color: #FFF4DC;
  border-color: #17171A;
  font-weight: 600;
}
.mxtp-btn-primary:hover {
  background-color: #34323A;
  border-color: #34323A;
}
`

	promptCSSDark = `
.mxtp-prompt-win {
  background-color: #0D0C10;
  color: #EDEAE4;
  font-family: Inter, system-ui, sans-serif;
  font-size: 13.5px;
}
.mxtp-trim {
  background-image: linear-gradient(to right, #FF4436 0%, #FF4436 20%, #FF8A1F 20%, #FF8A1F 40%, #FFB800 40%, #FFB800 60%, #3DBE7A 60%, #3DBE7A 80%, #3EC6E0 80%, #3EC6E0 100%);
}
.mxtp-head {
  background-color: #1F1E25;
  border-bottom: 1px solid #2B2930;
  padding: 13px 18px;
}
.mxtp-title {
  color: #EDEAE4;
  font-weight: 600;
  font-size: 14.5px;
}
.mxtp-body {
  background-color: #18171D;
  padding: 16px 18px 18px 18px;
}
.mxtp-muted {
  color: #A29DAA;
  font-size: 13px;
}
.mxtp-hint {
  font-size: 12px;
}
.mxtp-mono {
  color: #EDEAE4;
  font-family: monospace;
  font-size: 12px;
}
.mxtp-field-label {
  color: #CBC6CF;
  font-weight: 500;
  font-size: 12.5px;
}
.mxtp-entry {
  background-color: #131217;
  color: #EDEAE4;
  border: 1px solid #3C3943;
  border-radius: 6px;
  padding: 7px 10px;
  font-family: monospace;
  font-size: 13px;
}
.mxtp-entry:focus {
  border-color: #3EC6E0;
}
.mxtp-error {
  background-color: rgba(255, 107, 96, 0.14);
  color: #FF6B60;
  border-radius: 6px;
  padding: 8px 10px;
  font-size: 12.5px;
}
.mxtp-btn {
  background-image: none;
  background-color: #18171D;
  color: #EDEAE4;
  border: 1px solid #2B2930;
  border-radius: 6px;
  padding: 7px 14px;
  font-weight: 500;
  font-size: 13px;
}
.mxtp-btn:hover {
  background-color: #1F1E25;
  border-color: #3C3943;
}
.mxtp-btn-primary {
  background-image: none;
  background-color: #FFF4DC;
  color: #0A0A0C;
  border-color: #FFF4DC;
  font-weight: 600;
}
.mxtp-btn-primary:hover {
  background-color: #FFFFFF;
  border-color: #FFFFFF;
}
`
)

var (
	promptMu    sync.RWMutex
	promptState *promptSubmitter
)

//export goPasskeyPromptSubmit
func goPasskeyPromptSubmit(pinPtr *C.char, pinLen C.int, confirmPtr *C.char, confirmLen C.int, outErr **C.char, outFocus *C.int) C.int {
	promptMu.RLock()
	st := promptState
	promptMu.RUnlock()
	if st == nil {
		if outErr != nil {
			*outErr = C.CString("Passkey prompt is no longer active.")
		}
		return 0
	}

	var pinBytes []byte
	if pinPtr != nil && pinLen > 0 {
		pinBytes = C.GoBytes(unsafe.Pointer(pinPtr), pinLen)
	}
	var confirmBytes []byte
	if confirmPtr != nil && confirmLen > 0 {
		confirmBytes = C.GoBytes(unsafe.Pointer(confirmPtr), confirmLen)
	}

	gen := st.gen
	errMsg, focusTarget, started := st.startSubmit(pinBytes, confirmBytes, func(ok bool, msg string) {
		if ok {
			C.mixtape_prompt_gtk_submit_done(1, nil, C.uint64_t(gen))
			return
		}
		cErr := C.CString(msg)
		defer C.free(unsafe.Pointer(cErr))
		C.mixtape_prompt_gtk_submit_done(0, cErr, C.uint64_t(gen))
	})
	if !started {
		if outErr != nil && errMsg != "" {
			*outErr = C.CString(errMsg)
		}
		if outFocus != nil {
			*outFocus = C.int(focusTarget)
		}
		return 0
	}
	return 1
}

// FocusPasskeyPrompt raises and focuses the active native passkey PIN modal.
func FocusPasskeyPrompt() {
	C.mixtape_prompt_gtk_focus()
}

// ClosePasskeyPrompt closes the active native passkey PIN modal cleanly from any goroutine.
func ClosePasskeyPrompt() {
	C.mixtape_prompt_gtk_close()
}

// RunPasskeyPrompt opens the pure-GTK3 native passkey PIN modal (zero WebKit instantiated)
// and blocks until the user submits, cancels, or closes the window.
func RunPasskeyPrompt(cfg PasskeyPromptConfig) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	normalizePasskeyPromptDimensions(&cfg)

	var info PasskeyPromptInfo
	var fetchErr error
	if cfg.FetchInfo != nil {
		info, fetchErr = cfg.FetchInfo()
	}
	view := buildPasskeyPromptView(cfg.Title, info, fetchErr)

	st := newPromptSubmitter(cfg, view.ShowConfirm)
	promptMu.Lock()
	promptState = st
	promptMu.Unlock()
	defer func() {
		promptMu.Lock()
		if promptState == st {
			promptState = nil
		}
		promptMu.Unlock()
	}()

	doneCh := make(chan struct{})
	defer close(doneCh)

	if cfg.AutoCloseTestMS > 0 {
		go func(ms int) {
			timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				ClosePasskeyPrompt()
			case <-doneCh:
			}
		}(cfg.AutoCloseTestMS)
	}

	cssText := promptCSSLight
	darkMode := 0
	if cfg.DarkMode {
		cssText = promptCSSDark
		darkMode = 1
	}
	showConfirm := 0
	if view.ShowConfirm {
		showConfirm = 1
	}
	nonRes := 0
	if cfg.NonResizable {
		nonRes = 1
	}
	topMost := 0
	if cfg.AlwaysOnTop {
		topMost = 1
	}

	cWM := C.CString(policy.StartupWMClass)
	cTitle := C.CString(view.WindowTitle)
	cHeading := C.CString(view.Heading)
	cLede := C.CString(view.Lede)
	cOrigin := C.CString(view.OriginLine)
	cPINLabel := C.CString(view.PINLabel)
	cConfirmLabel := C.CString(view.ConfirmLabel)
	cSubmitLabel := C.CString(view.SubmitLabel)
	cCancelLabel := C.CString(view.CancelLabel)
	cHint := C.CString(view.HelperHint)
	cInitErr := C.CString(view.InitialError)
	cCSS := C.CString(cssText)
	defer C.free(unsafe.Pointer(cWM))
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cHeading))
	defer C.free(unsafe.Pointer(cLede))
	defer C.free(unsafe.Pointer(cOrigin))
	defer C.free(unsafe.Pointer(cPINLabel))
	defer C.free(unsafe.Pointer(cConfirmLabel))
	defer C.free(unsafe.Pointer(cSubmitLabel))
	defer C.free(unsafe.Pointer(cCancelLabel))
	defer C.free(unsafe.Pointer(cHint))
	defer C.free(unsafe.Pointer(cInitErr))
	defer C.free(unsafe.Pointer(cCSS))

	rc := C.mixtape_run_passkey_prompt_gtk(
		cWM, cTitle, cHeading, cLede, cOrigin,
		cPINLabel, cConfirmLabel, C.int(showConfirm),
		cSubmitLabel, cCancelLabel, cHint, cInitErr,
		cCSS, C.int(darkMode),
		C.int(cfg.Width), C.int(cfg.Height),
		C.int(cfg.MinWidth), C.int(cfg.MinHeight),
		C.int(nonRes), C.int(topMost),
		C.uint64_t(st.gen),
	)

	st.finish()

	if rc != 0 {
		return errors.New("GTK display initialization failed (no Wayland/X11/Broadway display available)")
	}
	return nil
}
