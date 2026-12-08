"""Validate native storage completion without changing historical readers."""

from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path, PurePosixPath, PureWindowsPath
import re
from typing import Any


class StorageReadyError(RuntimeError):
  """A run has no valid storage receipt from the requested producer."""


def _digest(path: Path) -> tuple[str, int]:
  digest = hashlib.sha256()
  with path.open("rb") as stream:
    before = os.fstat(stream.fileno())
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
      digest.update(chunk)
    after = os.fstat(stream.fileno())
  if (before.st_size, before.st_mtime_ns) != (after.st_size, after.st_mtime_ns):
    raise StorageReadyError(f"storage file changed during validation: {path}")
  return digest.hexdigest(), after.st_size


def _integer(value: Any) -> bool:
  return type(value) is int and value >= 0


def _reference(owner: Path, value: Any, expected: Path) -> None:
  if not isinstance(value, str) or not value or "\\" in value:
    raise StorageReadyError("storage references must use POSIX owner-relative paths")
  if PurePosixPath(value).is_absolute() or PureWindowsPath(value).drive or ":" in value:
    raise StorageReadyError("absolute storage reference is not portable")
  if (owner / value).resolve() != expected.resolve():
    raise StorageReadyError("storage receipt reference belongs to another run")


def validate_storage_ready(
    binary: os.PathLike[str] | str,
    base_path: os.PathLike[str] | str,
    unique_name: str,
    *,
    step: int | None = None,
    stop_reason: str | None = None,
) -> dict[str, Any]:
  """Validate a completed, quiescent run's native seal and return its receipt.

  A historical finish mark or a successful legacy process cannot substitute for
  this receipt. This function reads files only; it never opens a SQLite writer,
  repairs an archive, or certifies an active writer's future changes.
  """
  if not isinstance(unique_name, str) or not re.fullmatch(r"[A-Za-z0-9._-]+", unique_name) or unique_name in (".", "..", ".smp-storage"):
    raise StorageReadyError("invalid run name for storage receipt")
  base = Path(base_path).expanduser().resolve()
  path = base / ".smp-storage" / unique_name / "storage-ready.json"
  try:
    receipt = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(receipt, dict) or receipt.get("schema") != "smp-storage-ready-v1" or receipt.get("path_base") != "receipt":
      raise StorageReadyError("unsupported storage-ready receipt schema/path base")
    _reference(path.parent, receipt.get("run_directory"), base / unique_name)
    database = base / unique_name / "events.db"
    _reference(path.parent, receipt.get("database"), database)
    if receipt.get("simulation_complete") is not True or receipt.get("storage_ready") is not True:
      raise StorageReadyError("simulation completion and storage readiness are both required")
    if not _integer(receipt.get("step")) or not _integer(receipt.get("data_version")) or receipt.get("stop_reason") not in ("horizon", "halt", "already_finished"):
      raise StorageReadyError("invalid completed simulation state")
    if step is not None and (not _integer(step) or receipt["step"] != step):
      raise StorageReadyError("storage-ready step differs from terminal result")
    if stop_reason is not None and receipt["stop_reason"] != stop_reason:
      raise StorageReadyError("storage-ready stop reason differs from terminal result")
    checkpoint = receipt.get("checkpoint")
    if not isinstance(checkpoint, dict) or checkpoint.get("mode") != "RESTART" or type(checkpoint.get("busy")) is not int or checkpoint["busy"] != 0 or not _integer(checkpoint.get("log_frames")) or not _integer(checkpoint.get("checkpointed_frames")) or checkpoint["log_frames"] != checkpoint["checkpointed_frames"]:
      raise StorageReadyError("event WAL was not fully checkpointed")
    version = checkpoint.get("sqlite_version")
    if not isinstance(version, str) or not re.fullmatch(r"\d+\.\d+\.\d+", version) or tuple(map(int, version.split("."))) < (3, 51, 3):
      raise StorageReadyError("storage finalizer requires patched SQLite >= 3.51.3")
    counts = checkpoint.get("event_counts")
    count_keys = ("events", "rewiring_events", "post_events", "view_posts_events")
    if not isinstance(counts, dict) or any(not _integer(counts.get(key)) for key in count_keys) or counts["events"] != sum(counts[key] for key in count_keys[1:]):
      raise StorageReadyError("invalid sealed event counts")
    producer, _ = _digest(Path(binary).expanduser().resolve())
    if receipt.get("producer_sha256") != producer:
      raise StorageReadyError("storage-ready producer differs from the requested executable")
    digest, size = _digest(database)
    if not _integer(receipt.get("main_bytes")) or receipt["main_bytes"] != size or receipt.get("main_sha256") != digest:
      raise StorageReadyError("standalone main database differs from its storage-ready receipt")
    wal_size = receipt.get("wal_bytes")
    wal_digest = receipt.get("wal_sha256")
    if not _integer(wal_size) or not isinstance(wal_digest, str) or (wal_size == 0 and wal_digest != "") or (wal_size > 0 and not re.fullmatch(r"[0-9a-f]{64}", wal_digest)):
      raise StorageReadyError("invalid sealed WAL descriptor")
    wal = database.with_name(database.name + "-wal")
    try:
      current_wal_size = wal.stat().st_size
    except FileNotFoundError:
      current_wal_size = 0
    if current_wal_size > 0:
      current_digest, current_size = _digest(wal)
      if current_size != wal_size or current_digest != wal_digest:
        raise StorageReadyError("retained WAL changed after storage finalization")
    return receipt
  except (OSError, UnicodeError, json.JSONDecodeError) as exc:
    raise StorageReadyError(f"cannot validate storage-ready receipt for {unique_name}: {exc}") from exc
