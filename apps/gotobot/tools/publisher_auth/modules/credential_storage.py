"""Small helpers for keeping recoverable, private copies of credentials."""

from datetime import datetime, timezone
import os
from pathlib import Path
import shutil


def backup_existing_cookie(path):
    """Copy an existing credential beside itself without exposing its value."""
    target = Path(path)
    if target.is_symlink():
        raise ValueError("cookie symlink is not permitted")
    if not target.exists():
        return None
    if not target.is_file():
        raise ValueError("cookie path is not a regular file")

    stamp = datetime.now(timezone.utc).strftime("%Y%m%d_%H%M%S")
    prefix = target.name + ".bak." + stamp + "_qr_login"
    for suffix in range(100):
        name = prefix if suffix == 0 else f"{prefix}_{suffix:02d}"
        backup = target.with_name(name)
        try:
            descriptor = os.open(str(backup), os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        except FileExistsError:
            continue
        try:
            with target.open("rb") as source, os.fdopen(descriptor, "wb") as output:
                if os.name == "posix":
                    os.fchmod(output.fileno(), 0o600)
                shutil.copyfileobj(source, output)
                output.flush()
                os.fsync(output.fileno())
            return backup
        except Exception:
            try:
                backup.unlink(missing_ok=True)
            except OSError:
                pass
            raise
    raise OSError("could not allocate a unique cookie backup")
