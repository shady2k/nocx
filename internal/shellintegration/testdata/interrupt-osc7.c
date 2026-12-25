// Inject one EINTR per announcement before any bytes reach the PTY. Cover both
// glibc's buffered stdout (zsh printf) and direct writes (zsh/system).
#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int interrupt_once(const void *data, size_t len) {
    static int fired;
    const char cwd[] = "\033]7;file://";
    const char hello[] = "\033]636;H;";
    int kind = 0;
    if (len >= sizeof(cwd) - 1 && !memcmp(data, cwd, sizeof(cwd) - 1))
        kind = 1;
    if (len >= sizeof(hello) - 1 && !memcmp(data, hello, sizeof(hello) - 1))
        kind = 2;
    if (!kind || (fired & kind))
        return 0;
    fired |= kind;
    const char *marker = kind == 1 ? "OSC7-EINTR\n" : "HELLO-EINTR\n";
    // Startup can redirect stderr. Keep fault evidence separate from the PTY.
    const char *trace = getenv("NOCX_TEST_INTERRUPTS");
    int fd = trace ? open(trace, O_WRONLY | O_APPEND | O_CREAT, 0600) : -1;
    if (fd >= 0) {
        write(fd, marker, strlen(marker));
        close(fd);
    }
    errno = EINTR;
    return 1;
}

#ifdef __GLIBC__
#include <stdio_ext.h>
int fflush(FILE *stream) {
    if (stream == stdout && interrupt_once(stream->_IO_write_base, __fpending(stream))) {
        __fpurge(stream);
        errno = EINTR;
        return EOF;
    }
    int (*next)(FILE *) = dlsym(RTLD_NEXT, "fflush");
    return next(stream);
}
#endif

ssize_t write(int fd, const void *data, size_t len) {
    if (fd == STDOUT_FILENO && interrupt_once(data, len))
        return -1;
    ssize_t (*next)(int, const void *, size_t) = dlsym(RTLD_NEXT, "write");
    return next(fd, data, len);
}
