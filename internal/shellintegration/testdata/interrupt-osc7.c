// Inject one EINTR before any OSC 7 bytes reach the PTY. Cover both
// glibc's buffered stdout (zsh printf) and direct writes (zsh/system).
#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>

static int interrupt_once(const void *data, size_t len) {
    static int fired;
    const char prefix[] = "\033]7;file://";
    if (fired || len < sizeof(prefix) - 1 || memcmp(data, prefix, sizeof(prefix) - 1))
        return 0;
    fired = 1;
    fputs("OSC7-EINTR\n", stderr);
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
