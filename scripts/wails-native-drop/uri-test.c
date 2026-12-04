/* Test the production patch's GLib conversion against controlled URI data. */
#include "native_file_drop_gtk3.h"

int main(void)
{
    const struct {
        const char *uri;
        const char *path;
    } cases[] = {
        {"file:///tmp/Probe%20Note.txt", "/tmp/Probe Note.txt"},
        {"file:///tmp/Probe%2520Note.txt", "/tmp/Probe%20Note.txt"},
        {"file://localhost/tmp/%D1%84.txt", "/tmp/ф.txt"},
        {"file://remote.invalid/tmp/Probe.txt", NULL},
        {"https://remote.invalid/Probe.txt", NULL},
        {"file:///tmp/Probe%00.txt", NULL},
        {"file:///tmp/Probe%FF.txt", NULL},
    };

    for (guint i = 0; i < G_N_ELEMENTS(cases); i++) {
        gchar *path = local_drop_filename(cases[i].uri);
        g_assert_cmpstr(path, ==, cases[i].path);
        g_free(path);
    }
    g_print("GLib URI checks: %u passed\n", (guint)G_N_ELEMENTS(cases));
}
