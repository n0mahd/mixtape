#!/bin/sh
# Universal Mixtape installer for macOS and Linux:
#
#   curl -fsSL https://mxtp.dev/install.sh | sh
#
# Resolves the latest GitHub release tag once, verifies every downloaded file
# against SHA256SUMS from that release, and atomically installs:
#   - mxtp into ${MIXTAPE_INSTALL_DIR:-$HOME/.local/bin}/mxtp
#   - Mixtape.app on macOS into ${MIXTAPE_APP_DIR} (/Applications if writable,
#     otherwise $HOME/Applications), unless MIXTAPE_CLI_ONLY=1
#   - mixtape-desktop (+ mixtape-desktop-ui, passkey helper, and .desktop entry)
#     on graphical Linux sessions (DISPLAY or WAYLAND_DISPLAY set), unless MIXTAPE_CLI_ONLY=1
set -eu

tmp=""
staged=""
app_dir=""
app_stage=""
app_backup=""

cleanup() {
  if [ -n "$staged" ]; then
    rm -f "$staged"
  fi
  if [ -n "$app_stage" ]; then
    rm -rf "$app_stage"
  fi
  if [ -n "$app_backup" ]; then
    if [ -n "$app_dir" ] && [ -e "$app_backup/Mixtape.app" ] && [ ! -e "$app_dir/Mixtape.app" ]; then
      if mv "$app_backup/Mixtape.app" "$app_dir/Mixtape.app"; then
        rm -rf "$app_backup"
      else
        printf 'Warning: could not restore previous Mixtape.app; preserved at %s/Mixtape.app\n' "$app_backup" >&2
      fi
    else
      rm -rf "$app_backup"
    fi
  fi
  if [ -n "$tmp" ]; then
    rm -rf "$tmp"
  fi
}

die() {
  printf '%s\n' "$*" >&2
  exit 1
}

detect_os() {
  raw_os="$(uname -s 2>/dev/null || echo unknown)"
  case "$raw_os" in
    Darwin) printf '%s\n' "macos" ;;
    Linux)  printf '%s\n' "linux" ;;
    MINGW*|MSYS*|CYGWIN*|Windows*)
      die "Native Windows isn't supported yet ($raw_os). Run this installer inside WSL 2 (Linux) instead: https://mxtp.dev/download/"
      ;;
    *)
      die "Unsupported operating system: $raw_os. Mixtape supports macOS and Linux (and Windows via WSL 2)."
      ;;
  esac
}

detect_arch() {
  raw_arch="$(uname -m 2>/dev/null || echo unknown)"
  case "$raw_arch" in
    x86_64|amd64)   printf '%s\n' "x86_64" ;;
    aarch64|arm64)  printf '%s\n' "aarch64" ;;
    *)
      die "Unsupported CPU architecture: $raw_arch. Mixtape provides prebuilt binaries for x86_64 and aarch64/arm64."
      ;;
  esac
}

lookup_sum() {
  awk -v f="$1" '!/^[[:space:]]*#/ && NF == 2 && $2 == f && length($1) == 64 && $1 ~ /^[0-9a-fA-F]+$/ { print $1; exit }' "$tmp/SHA256SUMS"
}

verify_release_sums() {
  sums_file="$1"
  sig_file="$2"
  expected_tag="$3"

  allowed_signers="$tmp/allowed_signers"
  cat >"$allowed_signers" <<'EOF'
mixtape-release-primary-2026 namespaces="mixtape-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILMmndox+/fMAG8SmLoqKFPq7qyUBqy8fsBgd5UL+27a
mixtape-release-backup-2026 namespaces="mixtape-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMS6j/oKdOh6Fx5WmuTodg3tIfJKChyrQy4/xpDhKA+3
EOF
  chmod 600 "$allowed_signers"

  sig_ok=0
  sig_err=""
  for principal in mixtape-release-primary-2026 mixtape-release-backup-2026; do
    if sig_err="$(ssh-keygen -Y verify -f "$allowed_signers" -I "$principal" -n mixtape-release -s "$sig_file" < "$sums_file" 2>&1)"; then
      sig_ok=1
      break
    fi
  done
  if [ "$sig_ok" -ne 1 ]; then
    case "$sig_err" in
      *"unknown option"*|*"illegal option"*|*"invalid option"*|*"usage: ssh-keygen"*)
        die "Installed ssh-keygen is too old to verify release signatures (OpenSSH 8.2+ required). Nothing was installed."
        ;;
    esac
    die "Release signature verification failed for SHA256SUMS. Nothing was installed."
  fi

  line1=""
  IFS= read -r line1 < "$sums_file" || [ -n "$line1" ]
  cr="$(printf '\r')"
  case "$line1" in
    *"$cr") line1="${line1%"$cr"}" ;;
  esac
  case "$line1" in
    "# mixtape-release: "?*)
      manifest_tag="${line1#"# mixtape-release: "}"
      ;;
    *)
      die "Signed SHA256SUMS is missing its '# mixtape-release: <tag>' header on line 1. Nothing was installed."
      ;;
  esac
  if ! printf '%s\n' "$manifest_tag" | LC_ALL=C awk 'length($0) >= 1 && length($0) <= 128 && $0 ~ /^[!-~]+$/ { ok = 1 } END { exit !ok }'; then
    die "Signed SHA256SUMS has an invalid release tag header. Nothing was installed."
  fi
  if [ -n "$expected_tag" ] && [ "$manifest_tag" != "$expected_tag" ]; then
    die "Signed SHA256SUMS is for release $manifest_tag, not expected $expected_tag. Nothing was installed."
  fi
}

atomic_install_file() {
  src="$1"
  dst_dir="$2"
  dst_name="$3"
  mode="$4"
  mkdir -p "$dst_dir"
  staged="$(mktemp "$dst_dir/.${dst_name}.tmp.XXXXXX")"
  cp "$src" "$staged"
  chmod "$mode" "$staged"
  mv -f "$staged" "$dst_dir/$dst_name"
  staged=""
}

is_legacy_mixtape_desktop() {
  awk '
    BEGIN { has_name = 0; has_exec = 0; total = 0; too_big = 0 }
    {
      total += length($0) + 1
      if (total > 16384) { too_big = 1; exit }
      sub(/\r$/, "")
      if ($0 == "Name=Mixtape") has_name = 1
      if (substr($0, 1, 5) == "Exec=" && index($0, "mixtape-desktop") > 0) has_exec = 1
    }
    END { exit !(!too_big && has_name && has_exec) }
  ' < "$1" 2>/dev/null
}

is_hub_mixtape_webapp_desktop() {
  awk '
    BEGIN { has_name = 0; has_comment = 0; has_icon = 0; has_exec = 0; total = 0; too_big = 0 }
    {
      total += length($0) + 1
      if (total > 16384) { too_big = 1; exit }
      sub(/\r$/, "")
      if ($0 == "Name=Mixtape") has_name = 1
      if ($0 == "Comment=Mixtape") has_comment = 1
      if (substr($0, 1, 5) == "Icon=" && length($0) >= 23 && substr($0, length($0) - 17) == "/icons/Mixtape.png") has_icon = 1
      if (substr($0, 1, 5) == "Exec=" && (substr($0, 6, 22) == "omarchy-launch-webapp " || substr($0, 6, 9) == "xdg-open ")) has_exec = 1
    }
    END { exit !(!too_big && has_name && has_comment && has_icon && has_exec) }
  ' < "$1" 2>/dev/null
}

cleanup_legacy_linux_desktop_entries() {
  xdg_data="$1"
  canon_icon_installed="$2"
  [ -n "$xdg_data" ] && [ ! -L "$xdg_data" ] && [ -d "$xdg_data" ] || return 0

  apps_dir="$xdg_data/applications"
  if [ ! -L "$apps_dir" ] && [ -d "$apps_dir" ]; then
    legacy_desktop="$apps_dir/mixtape-desktop.desktop"
    if [ ! -L "$legacy_desktop" ] && [ -f "$legacy_desktop" ] && is_legacy_mixtape_desktop "$legacy_desktop"; then
      rm -f "$legacy_desktop" || true
    fi
    hub_desktop="$apps_dir/Mixtape.desktop"
    if [ ! -L "$hub_desktop" ] && [ -f "$hub_desktop" ] && is_hub_mixtape_webapp_desktop "$hub_desktop"; then
      rm -f "$hub_desktop" || true
    fi
  fi

  if [ "$canon_icon_installed" -eq 1 ]; then
    icons_dir="$xdg_data/icons/hicolor/512x512/apps"
    if [ ! -L "$xdg_data/icons" ] && [ ! -L "$xdg_data/icons/hicolor" ] &&
      [ ! -L "$xdg_data/icons/hicolor/512x512" ] && [ ! -L "$icons_dir" ] && [ -d "$icons_dir" ]; then
      canon_icon="$icons_dir/mixtape.png"
      legacy_icon="$icons_dir/mixtape-desktop.png"
      if [ ! -L "$canon_icon" ] && [ -f "$canon_icon" ] && [ ! -L "$legacy_icon" ] && [ -f "$legacy_icon" ]; then
        rm -f "$legacy_icon" || true
      fi
    fi
  fi
}

validate_tar_entries() {
  archive="$1"
  mode="$2"
  list_file="$tmp/tar-list"
  verbose_file="$tmp/tar-vlist"
  tar -tzf "$archive" > "$list_file" 2>/dev/null || return 1
  [ -s "$list_file" ] || return 1
  tar -tvzf "$archive" > "$verbose_file" 2>/dev/null || return 1
  [ -s "$verbose_file" ] || return 1
  while IFS= read -r line; do
    case "$line" in
      -*|d*) ;;
      *)
        rm -f "$list_file" "$verbose_file"
        return 1
        ;;
    esac
  done < "$verbose_file"
  while IFS= read -r entry; do
    case "$entry" in
      /*|..|../*|*/..|*/../*)
        rm -f "$list_file" "$verbose_file"
        return 1
        ;;
    esac
    if [ "$mode" = "macos-app" ]; then
      case "$entry" in
        Mixtape.app|Mixtape.app/*) ;;
        *)
          rm -f "$list_file" "$verbose_file"
          return 1
          ;;
      esac
    elif [ "$mode" = "linux-desktop" ]; then
      case "$entry" in
        */*)
          rm -f "$list_file" "$verbose_file"
          return 1
          ;;
        mixtape-desktop|mixtape-desktop-ui|mixtape-passkey-helper|mixtape.desktop|icon-512.png) ;;
        *)
          rm -f "$list_file" "$verbose_file"
          return 1
          ;;
      esac
    else
      rm -f "$list_file" "$verbose_file"
      return 1
    fi
  done < "$list_file"
  rm -f "$list_file" "$verbose_file"
  return 0
}

main() {
  trap cleanup EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM

  os="$(detect_os)"
  arch="$(detect_arch)"

  command -v curl >/dev/null 2>&1 || die "curl isn't installed. Nothing was installed."
  command -v awk >/dev/null 2>&1 || die "awk isn't installed. Nothing was installed."
  command -v ssh-keygen >/dev/null 2>&1 ||
    die "ssh-keygen (OpenSSH) isn't installed, so the release signature can't be verified. Nothing was installed."
  if command -v sha256sum >/dev/null 2>&1; then
    verify() { printf '%s  %s\n' "$1" "$2" | sha256sum -c -; }
  elif command -v shasum >/dev/null 2>&1; then
    verify() { printf '%s  %s\n' "$1" "$2" | shasum -a 256 -c -; }
  else
    die "Neither sha256sum nor shasum is installed, so the download can't be verified. Nothing was installed."
  fi

  tag=""
  if [ -n "${MIXTAPE_RELEASE_URL:-}" ]; then
    case "$MIXTAPE_RELEASE_URL" in
      https://?*) base="${MIXTAPE_RELEASE_URL%/}" ;;
      *) die "MIXTAPE_RELEASE_URL must start with https://. Nothing was installed." ;;
    esac
    case "$base" in
      */releases/download/*)
        tag="${base##*/releases/download/}"
        tag="${tag%%\?*}"
        tag="${tag%%/*}"
        ;;
    esac
  else
    effective="$(curl --proto '=https' --tlsv1.2 -fsSLI --connect-timeout 10 --max-time 30 \
      -o /dev/null -w '%{url_effective}' "https://github.com/n0mahd/mixtape/releases/latest" 2>/dev/null)" ||
      die "Couldn't reach GitHub to check for a release. Nothing was installed."
    case "$effective" in
      https://github.com/n0mahd/mixtape/releases/tag/*)
        tag="${effective#https://github.com/n0mahd/mixtape/releases/tag/}"
        tag="${tag%%\?*}"
        tag="${tag%%/*}"
        ;;
      *)
        tag=""
        ;;
    esac
    if [ -z "$tag" ] || [ "$tag" = "." ] || [ "$tag" = ".." ]; then
      die "No Mixtape release has been published yet; clone https://github.com/n0mahd/mixtape and build from source. Nothing was installed."
    fi
    base="https://github.com/n0mahd/mixtape/releases/download/$tag"
  fi

  asset="mxtp-${os}-${arch}"
  tmp="$(mktemp -d)"
  chmod 700 "$tmp"

  curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --max-time 30 \
    -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" ||
    die "Couldn't download SHA256SUMS from $base. Nothing was installed."

  curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --max-time 30 \
    -o "$tmp/SHA256SUMS.sig" "$base/SHA256SUMS.sig" ||
    die "Couldn't download SHA256SUMS.sig from $base. Nothing was installed."

  verify_release_sums "$tmp/SHA256SUMS" "$tmp/SHA256SUMS.sig" "$tag"

  sum="$(lookup_sum "$asset")"
  [ -n "$sum" ] || die "SHA256SUMS has no entry for $asset. Nothing was installed."

  curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --speed-limit 1024 --speed-time 30 \
    -o "$tmp/$asset" "$base/$asset" ||
    die "Couldn't download $asset from $base. Nothing was installed."

  verify "$sum" "$tmp/$asset" >/dev/null 2>&1 ||
    die "Checksum mismatch for $asset. Nothing was installed."

  # Decide whether to also download and stage Mixtape Desktop before writing anything.
  want_desktop=0
  desktop_asset=""
  desktop_sum=""
  desktop_mode=""
  desktop_skipped_note=""

  if [ "${MIXTAPE_CLI_ONLY:-0}" != "1" ]; then
    if [ "$os" = "macos" ]; then
      desktop_asset="Mixtape-macos-${arch}.app.tar.gz"
      desktop_mode="macos-app"
      desktop_sum="$(lookup_sum "$desktop_asset")"
      if [ -n "$desktop_sum" ]; then
        want_desktop=1
      else
        desktop_skipped_note="Note: this release does not include Mixtape.app; installed mxtp CLI only."
      fi
    elif [ "$os" = "linux" ] && { [ -n "${DISPLAY:-}" ] || [ -n "${WAYLAND_DISPLAY:-}" ]; }; then
      desktop_asset="mixtape-desktop-linux-${arch}.tar.gz"
      desktop_mode="linux-desktop"
      desktop_sum="$(lookup_sum "$desktop_asset")"
      if [ -n "$desktop_sum" ]; then
        want_desktop=1
      else
        desktop_skipped_note="Note: this release does not include Mixtape Desktop for Linux; installed mxtp CLI only."
      fi
    fi
  fi

  extract_dir=""
  if [ "$want_desktop" -eq 1 ]; then
    command -v tar >/dev/null 2>&1 || die "tar isn't installed, so $desktop_asset can't be extracted. Nothing was installed."
    command -v find >/dev/null 2>&1 || die "find isn't installed, so $desktop_asset can't be verified. Nothing was installed."

    curl --proto '=https' --tlsv1.2 -fsSL --connect-timeout 10 --speed-limit 1024 --speed-time 30 \
      -o "$tmp/$desktop_asset" "$base/$desktop_asset" ||
      die "Couldn't download $desktop_asset from $base. Nothing was installed."

    verify "$desktop_sum" "$tmp/$desktop_asset" >/dev/null 2>&1 ||
      die "Checksum mismatch for $desktop_asset. Nothing was installed."

    validate_tar_entries "$tmp/$desktop_asset" "$desktop_mode" ||
      die "Refusing to extract unsafe archive $desktop_asset. Nothing was installed."

    extract_dir="$tmp/desktop-extract"
    mkdir -p "$extract_dir"
    tar -xzf "$tmp/$desktop_asset" -C "$extract_dir" ||
      die "Couldn't extract $desktop_asset. Nothing was installed."

    found_unsafe="$(find "$extract_dir" ! -type f ! -type d)" ||
      die "Couldn't verify extracted archive $desktop_asset. Nothing was installed."
    if [ -n "$found_unsafe" ]; then
      die "Refusing archive $desktop_asset containing unsafe entries. Nothing was installed."
    fi

    if [ "$desktop_mode" = "macos-app" ]; then
      [ -d "$extract_dir/Mixtape.app" ] && [ ! -L "$extract_dir/Mixtape.app" ] &&
        [ -f "$extract_dir/Mixtape.app/Contents/MacOS/mixtape-desktop" ] &&
        [ ! -L "$extract_dir/Mixtape.app/Contents/MacOS/mixtape-desktop" ] &&
        [ -s "$extract_dir/Mixtape.app/Contents/MacOS/mixtape-desktop" ] ||
        die "Archive $desktop_asset did not contain a valid Mixtape.app bundle. Nothing was installed."
      [ -f "$extract_dir/Mixtape.app/Contents/MacOS/mixtape-desktop-ui" ] &&
        [ ! -L "$extract_dir/Mixtape.app/Contents/MacOS/mixtape-desktop-ui" ] &&
        [ -s "$extract_dir/Mixtape.app/Contents/MacOS/mixtape-desktop-ui" ] ||
        die "Archive $desktop_asset is missing the required UI companion binary (Mixtape.app/Contents/MacOS/mixtape-desktop-ui) and may be an incompatible legacy release. Nothing was installed."
    else
      [ -f "$extract_dir/mixtape-desktop" ] && [ ! -L "$extract_dir/mixtape-desktop" ] &&
        [ -s "$extract_dir/mixtape-desktop" ] ||
        die "Archive $desktop_asset did not contain mixtape-desktop. Nothing was installed."
      [ -f "$extract_dir/mixtape-desktop-ui" ] && [ ! -L "$extract_dir/mixtape-desktop-ui" ] &&
        [ -s "$extract_dir/mixtape-desktop-ui" ] ||
        die "Archive $desktop_asset is missing the required UI companion binary (mixtape-desktop-ui) and may be an incompatible legacy release. Nothing was installed."
    fi
  fi

  if [ -n "${MIXTAPE_INSTALL_DIR:-}" ]; then
    install_dir="$MIXTAPE_INSTALL_DIR"
  elif [ -n "${HOME:-}" ]; then
    install_dir="$HOME/.local/bin"
  else
    die "Neither MIXTAPE_INSTALL_DIR nor HOME is set. Nothing was installed."
  fi
  case "$install_dir" in
    /) ;;
    */) install_dir="${install_dir%/}" ;;
  esac

  app_dir=""
  if [ "$want_desktop" -eq 1 ] && [ "$desktop_mode" = "macos-app" ]; then
    if [ -n "${MIXTAPE_APP_DIR:-}" ]; then
      app_dir="$MIXTAPE_APP_DIR"
    elif [ -d "/Applications" ] && [ -w "/Applications" ]; then
      app_dir="/Applications"
    elif [ -n "${HOME:-}" ]; then
      app_dir="$HOME/Applications"
    else
      die "Neither MIXTAPE_APP_DIR nor HOME is set. Nothing was installed."
    fi
    case "$app_dir" in
      /) ;;
      */) app_dir="${app_dir%/}" ;;
    esac
    if [ -L "$app_dir/Mixtape.app" ]; then
      die "Refusing to replace symlink at $app_dir/Mixtape.app. Nothing was installed."
    fi
  fi

  # Ensure install_dir is not group- or world-writable (e.g. under umask 0002)
  # so Linux mixtape-passkey-helper verification accepts its parent directory.
  if [ ! -e "$install_dir" ]; then
    mkdir -p "$install_dir"
    chmod go-w "$install_dir"
  elif [ -d "$install_dir" ] && [ ! -L "$install_dir" ]; then
    chmod go-w "$install_dir" 2>/dev/null || true
  fi

  # Atomically install mxtp.
  atomic_install_file "$tmp/$asset" "$install_dir" "mxtp" 755

  # Atomically install Mixtape Desktop when staged.
  desktop_installed=0
  if [ "$want_desktop" -eq 1 ] && [ "$desktop_mode" = "macos-app" ]; then
    mkdir -p "$app_dir"
    app_stage="$(mktemp -d "$app_dir/.Mixtape.app.tmp.XXXXXX")"
    cp -R "$extract_dir/Mixtape.app/." "$app_stage/"
    chmod 755 "$app_stage" "$app_stage/Contents/MacOS/mixtape-desktop" "$app_stage/Contents/MacOS/mixtape-desktop-ui"
    if [ -e "$app_dir/Mixtape.app" ]; then
      app_backup="$(mktemp -d "$app_dir/.Mixtape.app.old.XXXXXX")"
      mv "$app_dir/Mixtape.app" "$app_backup/Mixtape.app"
      if mv "$app_stage" "$app_dir/Mixtape.app"; then
        app_stage=""
        rm -rf "$app_backup"
        app_backup=""
      else
        if mv "$app_backup/Mixtape.app" "$app_dir/Mixtape.app"; then
          rm -rf "$app_backup"
          app_backup=""
          die "Couldn't replace $app_dir/Mixtape.app (restored previous version)."
        else
          preserved_backup="$app_backup/Mixtape.app"
          app_backup=""
          die "Couldn't replace $app_dir/Mixtape.app or restore the previous version. Previous Mixtape.app preserved at $preserved_backup."
        fi
      fi
    else
      mv "$app_stage" "$app_dir/Mixtape.app"
      app_stage=""
    fi
    desktop_installed=1
  elif [ "$want_desktop" -eq 1 ] && [ "$desktop_mode" = "linux-desktop" ]; then
    atomic_install_file "$extract_dir/mixtape-desktop-ui" "$install_dir" "mixtape-desktop-ui" 755
    atomic_install_file "$extract_dir/mixtape-desktop" "$install_dir" "mixtape-desktop" 755
    if [ -f "$extract_dir/mixtape-passkey-helper" ]; then
      atomic_install_file "$extract_dir/mixtape-passkey-helper" "$install_dir" "mixtape-passkey-helper" 755
    fi
    data_home=""
    if [ -n "${XDG_DATA_HOME:-}" ]; then
      data_home="$XDG_DATA_HOME"
    elif [ -n "${HOME:-}" ]; then
      data_home="$HOME/.local/share"
    fi
    if [ -n "$data_home" ]; then
      if [ -f "$extract_dir/mixtape.desktop" ]; then
        MIXTAPE_EXEC_DIR="$install_dir" awk '
          BEGIN {
            d = ENVIRON["MIXTAPE_EXEC_DIR"]
            raw = (d == "/" ? "/mixtape-desktop" : d "/mixtape-desktop")
            esc = ""
            n = length(raw)
            for (i = 1; i <= n; i++) {
              c = substr(raw, i, 1)
              if (c == "\\") esc = esc "\\\\\\\\"
              else if (c == "\"") esc = esc "\\\\\""
              else if (c == "$") esc = esc "\\\\$"
              else if (c == "`") esc = esc "\\\\`"
              else if (c == "%") esc = esc "%%"
              else esc = esc c
            }
          }
          {
            if ($0 == "Exec=mixtape-desktop %u")
              print "Exec=\"" esc "\" %u"
            else
              print
          }
        ' "$extract_dir/mixtape.desktop" > "$tmp/mixtape.desktop"
        atomic_install_file "$tmp/mixtape.desktop" "$data_home/applications" "mixtape.desktop" 644
      fi
      icon_installed=0
      if [ -f "$extract_dir/icon-512.png" ]; then
        atomic_install_file "$extract_dir/icon-512.png" "$data_home/icons/hicolor/512x512/apps" "mixtape.png" 644
        icon_installed=1
      fi
      cleanup_legacy_linux_desktop_entries "$data_home" "$icon_installed"
      if command -v update-desktop-database >/dev/null 2>&1; then
        update-desktop-database "$data_home/applications" >/dev/null 2>&1 || true
      fi
      if command -v gtk-update-icon-cache >/dev/null 2>&1; then
        gtk-update-icon-cache -f -t "$data_home/icons/hicolor" >/dev/null 2>&1 || true
      fi
    fi
    desktop_installed=1
  fi

  if [ -n "$tag" ]; then
    printf 'Installed mxtp %s (%s/%s) to %s/mxtp\n' "$tag" "$os" "$arch" "$install_dir"
  else
    printf 'Installed mxtp (%s/%s) to %s/mxtp\n' "$os" "$arch" "$install_dir"
  fi

  if [ "$desktop_installed" -eq 1 ]; then
    if [ "$os" = "macos" ]; then
      printf 'Installed Mixtape.app to %s/Mixtape.app\n' "$app_dir"
    else
      printf 'Installed Mixtape Desktop to %s/mixtape-desktop\n' "$install_dir"
    fi
  elif [ -n "$desktop_skipped_note" ]; then
    printf '%s\n' "$desktop_skipped_note"
  fi

  case ":${PATH:-}:" in
    *":$install_dir:"*) ;;
    *)
      printf '\n%s is not on your PATH. Add it to your shell profile:\n' "$install_dir"
      printf '  export PATH="%s:$PATH"\n' "$install_dir"
      ;;
  esac

  if [ "$os" = "macos" ]; then
    printf '\nNext steps:\n'
    if [ "$desktop_installed" -eq 1 ]; then
      printf '  Open Mixtape Desktop:       open -a Mixtape  (or from %s)\n' "$app_dir"
      printf '                              Set up this Mac as its own hub, or pair with an existing hub.\n'
    fi
    printf '  Start a private hub (CLI):  mxtp hub init\n'
    printf '  Pair with a hub (CLI):      mxtp pair <hub-url> <code>\n'
    printf '\nQuick start: https://docs.mxtp.dev/quick-start/\n'
  else
    printf '\nNext steps (the same mxtp binary runs both the client and the hub):\n'
    if [ "$desktop_installed" -eq 1 ]; then
      printf '  Open Mixtape Desktop:       %s/mixtape-desktop  (or from your app launcher)\n' "$install_dir"
    fi
    printf '  Start a private hub here:   mxtp hub init\n'
    printf '  Pair with an existing hub:  mxtp pair <hub-url> <code>\n'
    printf '\nQuick start: https://docs.mxtp.dev/quick-start/\n'
  fi
}

main "$@"
