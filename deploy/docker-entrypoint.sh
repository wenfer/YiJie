#!/bin/sh
set -e

CFG_DIR="${YIJIE_CONFIG_DIR:-/config}"
DATA_DIR="${YIJIE_DATA_DIR:-/data}"

if [ "$(id -u)" = "0" ]; then
  mkdir -p "$CFG_DIR" "$DATA_DIR"

  TARGET_UID="${PUID:-1000}"
  TARGET_GID="${PGID:-1000}"

  case "$TARGET_UID" in
    ''|*[!0-9]*)
      echo "YiJie entrypoint error: PUID must be a non-negative integer, got '$TARGET_UID'" >&2
      exit 1
      ;;
  esac
  case "$TARGET_GID" in
    ''|*[!0-9]*)
      echo "YiJie entrypoint error: PGID must be a non-negative integer, got '$TARGET_GID'" >&2
      exit 1
      ;;
  esac

  for d in "$CFG_DIR" "$DATA_DIR"; do
    cur_owner="$(stat -c '%u:%g' "$d" 2>/dev/null || echo '')"
    if [ "$cur_owner" != "${TARGET_UID}:${TARGET_GID}" ]; then
      chown -R "${TARGET_UID}:${TARGET_GID}" "$d"
    fi
  done

  if [ "$TARGET_UID" != "0" ] || [ "$TARGET_GID" != "0" ]; then
    SUPP_GROUPS=""
    for grp in video render; do
      gid="$(getent group "$grp" 2>/dev/null | cut -d: -f3 || true)"
      if [ -n "$gid" ]; then
        if [ -z "$SUPP_GROUPS" ]; then
          SUPP_GROUPS="$gid"
        else
          SUPP_GROUPS="${SUPP_GROUPS},${gid}"
        fi
      fi
    done

    if [ -n "$SUPP_GROUPS" ]; then
      exec setpriv --reuid="$TARGET_UID" --regid="$TARGET_GID" --groups="$SUPP_GROUPS" /usr/local/bin/yijie "$@"
    else
      exec setpriv --reuid="$TARGET_UID" --regid="$TARGET_GID" --clear-groups /usr/local/bin/yijie "$@"
    fi
  fi
fi

exec /usr/local/bin/yijie "$@"
