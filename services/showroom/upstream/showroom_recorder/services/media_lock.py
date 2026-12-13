"""Stable sidecar locks shared by recording, upload, and source cleanup."""

import errno
import os
from contextlib import contextmanager


def acquire_source_lock(source_path, *, exclusive=True, blocking=True):
    """Acquire a permanent sidecar lock; callers must never unlink its path."""
    lock_path = os.path.abspath(os.fspath(source_path)) + ".lock"
    flags = os.O_CREAT | os.O_RDWR
    fd = os.open(lock_path, flags, 0o600)
    try:
        if os.name == "nt":
            import msvcrt

            if os.fstat(fd).st_size == 0:
                os.write(fd, b"\0")
            os.lseek(fd, 0, os.SEEK_SET)
            mode = msvcrt.LK_LOCK if blocking else msvcrt.LK_NBLCK
            msvcrt.locking(fd, mode, 1)
        else:
            import fcntl

            mode = fcntl.LOCK_EX if exclusive else fcntl.LOCK_SH
            if not blocking:
                mode |= fcntl.LOCK_NB
            fcntl.flock(fd, mode)
        return fd
    except OSError as exc:
        os.close(fd)
        if not blocking and exc.errno in (errno.EACCES, errno.EAGAIN, errno.EDEADLK):
            return None
        raise


def release_source_lock(lock_handle):
    if lock_handle is None:
        return
    try:
        if os.name == "nt":
            import msvcrt

            os.lseek(lock_handle, 0, os.SEEK_SET)
            msvcrt.locking(lock_handle, msvcrt.LK_UNLCK, 1)
        else:
            import fcntl

            fcntl.flock(lock_handle, fcntl.LOCK_UN)
    finally:
        os.close(lock_handle)


@contextmanager
def source_lock(source_path, *, exclusive=True, blocking=True):
    handle = acquire_source_lock(source_path, exclusive=exclusive, blocking=blocking)
    if handle is None:
        raise BlockingIOError(errno.EWOULDBLOCK, "source is locked", os.fspath(source_path))
    try:
        yield handle
    finally:
        release_source_lock(handle)
