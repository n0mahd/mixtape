//go:build unix

package app

const (
	mxtpServiceTemplate = `[Unit]
Description=Mixtape client: apply the latest signed update

[Service]
Type=oneshot
ExecStart=%h/.local/bin/mxtp run
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
LockPersonality=yes
ProtectKernelTunables=yes
SystemCallArchitectures=native
TimeoutStartSec=10min
`

	mxtpTimerTemplate = `[Unit]
Description=Run mxtp every minute

[Timer]
OnBootSec=2min
OnCalendar=*:*:00
Persistent=true

[Install]
WantedBy=timers.target
`

	// #nosec G101 -- systemd user unit template, not a credential
	mxtpWakeServiceTemplate = `[Unit]
Description=Mixtape client: apply a new update as soon as the hub has it

[Service]
ExecStart=%h/.local/bin/mxtp wake --trigger=systemd
Restart=always
RestartSec=5
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=read-only
ReadOnlyPaths=-%h/.config/mixtape -%h/.local/state/mixtape-client
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
LockPersonality=yes
RestrictRealtime=yes
ProtectKernelTunables=yes
SystemCallArchitectures=native

[Install]
WantedBy=default.target
`

	hubServiceTemplate = `[Unit]
Description=Mixtape hub (web UI over a Unix socket for tailscale serve)

[Service]
ExecStart=%h/.local/bin/mxtp hub
Restart=on-failure
RuntimeDirectory=mixtape
RuntimeDirectoryMode=0700
StateDirectory=mixtape-hub
StateDirectoryMode=0700
UMask=0077
NoNewPrivileges=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
LockPersonality=yes
RestrictRealtime=yes
SystemCallFilter=@system-service @mount @pkey
SystemCallArchitectures=native
MemoryMax=2G
TasksMax=512
Environment=MALLOC_ARENA_MAX=2 GLIBC_TUNABLES=glibc.malloc.mmap_threshold=2097152:glibc.malloc.trim_threshold=4194304
MemoryTHP=disable

[Install]
WantedBy=default.target
`

	mxtpPlistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>dev.mxtp.mxtp</string>
  <key>ProgramArguments</key>
  <array>
    <string>__HOME__/.local/bin/mxtp</string>
    <string>run</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>__HOME__</string>
    <key>PATH</key>
    <string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>StartInterval</key>
  <integer>60</integer>
  <key>Umask</key>
  <integer>63</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>AbandonProcessGroup</key>
  <true/>
  <key>StandardOutPath</key>
  <string>__HOME__/Library/Logs/mxtp.log</string>
  <key>StandardErrorPath</key>
  <string>__HOME__/Library/Logs/mxtp.log</string>
</dict>
</plist>
`

	// #nosec G101 -- macOS launchd plist template, not a credential
	mxtpWakePlistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>dev.mxtp.mxtp-wake</string>
  <key>ProgramArguments</key>
  <array>
    <string>__HOME__/.local/bin/mxtp</string>
    <string>wake</string>
    <string>--trigger=launchd</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>__HOME__</string>
    <key>PATH</key>
    <string>/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>5</integer>
  <key>Umask</key>
  <integer>63</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>__HOME__/Library/Logs/mxtp.log</string>
  <key>StandardErrorPath</key>
  <string>__HOME__/Library/Logs/mxtp.log</string>
</dict>
</plist>
`
)
