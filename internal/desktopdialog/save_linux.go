//go:build linux && cgo && gtk3 && !android && !server

package desktopdialog

/*
#cgo pkg-config: gtk+-3.0
#include <gtk/gtk.h>
#include <stdlib.h>

static gboolean remove_appdir_shortcut(GSignalInvocationHint *hint,
                                      guint n_values,
                                      const GValue *values,
                                      gpointer appdir) {
	GObject *widget = g_value_get_object(&values[0]);
	if (GTK_IS_FILE_CHOOSER_WIDGET(widget)) {
		GtkFileChooser *chooser = GTK_FILE_CHOOSER(widget);
		if (gtk_file_chooser_get_action(chooser) == GTK_FILE_CHOOSER_ACTION_SAVE) {
			gtk_file_chooser_remove_shortcut_folder(chooser, appdir, NULL);
		}
	}
	return TRUE;
}

static guint widget_map_signal(void) {
	return g_signal_lookup("map", GTK_TYPE_WIDGET);
}

static gulong watch_save_chooser(guint signal, const char *appdir) {
	return g_signal_add_emission_hook(signal, 0, remove_appdir_shortcut,
	                                  g_strdup(appdir), g_free);
}
*/
import "C"

import (
	"os"
	"path/filepath"
	"unsafe"
)

// PromptSaveFile runs the initialized desktop's native save prompt.
func PromptSaveFile(prompt func() (string, error)) (string, error) {
	// AppRun starts in APPDIR so WebKit can find its helpers. GTK3 adds
	// that working directory as an application shortcut when the chooser
	// widget maps, even when Wails sets a different starting directory.
	// The map signal runs its class handler before our hook. Remove only
	// that shortcut while Wails shows this save dialog.
	cwd, err := os.Getwd()
	if err == nil && os.Getenv("APPIMAGE") != "" && cwd == filepath.Clean(os.Getenv("APPDIR")) {
		if signal := C.widget_map_signal(); signal != 0 {
			path := C.CString(cwd)
			hook := C.watch_save_chooser(signal, path)
			C.free(unsafe.Pointer(path))
			if hook != 0 {
				defer C.g_signal_remove_emission_hook(signal, hook)
			}
		}
	}
	return prompt()
}
