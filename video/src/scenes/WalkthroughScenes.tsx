import React from "react";
import { Easing, interpolate, spring, useCurrentFrame, useVideoConfig } from "remotion";
import {
  AgentIcon,
  AgentName,
  CassetteGraphic,
  DeviceIcon,
} from "../components/MixtapeGraphics";
import { StepHeader } from "../components/StudioChrome";
import {
  LuminousRibbon,
  TwistingBraid,
  sampleCubic,
} from "../components/TapeEngine";
import {
  CAPABILITIES,
  COLORS,
  FONTS,
  HARDWARE_CARD,
  HARDWARE_WELL,
  KEYCAP_STYLE,
  STRIPE_GRADIENT,
  STRIPES,
} from "../theme";

/**
 * Scene 2 · 01 EDIT ANYWHERE
 * "Edit from anywhere — your editor, a terminal, an agent, or the web UI.
 *  Every change commits to git, syncs with your hub, and updates every device."
 * Visually centers on editing from ANYWHERE (4 equal surfaces -> luminous ribbons into Hub ->
 * exact website twisting 5-colour braids down to every device).
 */
export const SceneEditSync: React.FC<{ durationInFrames: number }> = ({
  durationInFrames,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();

  const exitOp = interpolate(
    frame,
    [durationInFrames - 8, durationInFrames],
    [1, 0],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
  );

  const commitFrame = Math.round(durationInFrames * 0.45);
  const committed = frame >= commitFrame;
  const syncT = interpolate(frame, [commitFrame + 6, commitFrame + 64], [0, 1], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
    easing: Easing.out(Easing.cubic),
  });
  const synced = frame >= commitFrame + 56;

  const sources = [
    { label: "Your Editor", sub: "VS Code, Neovim, Cursor", at: 10, color: COLORS.red },
    { label: "Terminal / CLI", sub: "mixtaped skills · git", at: 28, color: COLORS.orange },
    { label: "From an Agent", sub: "Built-in Mixtape MCP", at: 46, color: COLORS.amber },
    { label: "Web UI", sub: "Optional hub dashboard", at: 64, color: COLORS.green },
  ];

  // Luminous ribbons from the 4 peer edit surfaces into the Hub
  const sourcePaths = React.useMemo(() => {
    const startXs = [215, 535, 855, 1175];
    return startXs.map((x0) =>
      sampleCubic(
        { x: x0, y: 0 },
        { x: x0, y: 48 },
        { x: 695, y: 36 },
        { x: 695, y: 84 },
        40
      )
    );
  }, []);

  const devices: {
    name: string;
    icon: "laptop" | "desktop" | "server";
    agents: AgentName[];
  }[] = [
    { name: "MacBook Pro", icon: "laptop", agents: ["claude", "codex", "cursor"] },
    { name: "Windows PC", icon: "desktop", agents: ["antigravity", "opencode", "pi"] },
    { name: "Linux Server", icon: "server", agents: ["claude", "copilot", "t3"] },
  ];

  return (
    <div
      style={{
        position: "relative",
        width: "100%",
        height: "100%",
        opacity: exitOp,
        padding: "86px 90px 120px",
        display: "flex",
        flexDirection: "column",
        alignItems: "center",
        gap: 0,
      }}
    >
      <StepHeader
        step="01"
        title="Work From Anywhere · Sync Everywhere"
        stripeColor={COLORS.red}
        localFrame={frame}
      />

      {/* Top row: 4 equal edit surfaces */}
      <div
        style={{
          marginTop: 28,
          display: "grid",
          gridTemplateColumns: "repeat(4, 300px)",
          gap: 20,
        }}
      >
        {sources.map((src) => {
          const p = spring({
            frame: frame - src.at,
            fps,
            config: { damping: 16, stiffness: 170 },
          });
          return (
            <div
              key={src.label}
              style={{
                ...KEYCAP_STYLE,
                padding: "16px 18px",
                display: "flex",
                alignItems: "center",
                gap: 14,
                opacity: p,
                transform: `translateY(${interpolate(p, [0, 1], [-14, 0])}px)`,
              }}
            >
              <span
                style={{
                  width: 6,
                  height: 36,
                  borderRadius: 3,
                  background: src.color,
                  boxShadow: `0 0 10px ${src.color}`,
                  flexShrink: 0,
                }}
              />
              <div>
                <div style={{ fontSize: 19, fontWeight: 700, color: COLORS.cream }}>
                  {src.label}
                </div>
                <div
                  style={{
                    fontFamily: FONTS.mono,
                    fontSize: 12.5,
                    color: COLORS.muted,
                    marginTop: 2,
                  }}
                >
                  {src.sub}
                </div>
              </div>
            </div>
          );
        })}
      </div>

      {/* 4 luminous cream-shined ribbons converging into Hub */}
      <svg width="1390" height="86" viewBox="0 0 1390 86" style={{ overflow: "visible" }}>
        {sourcePaths.map((p, idx) => {
          const draw = interpolate(
            frame,
            [sources[idx].at + 8, sources[idx].at + 42],
            [0, 1],
            { extrapolateLeft: "clamp", extrapolateRight: "clamp", easing: Easing.out(Easing.cubic) }
          );
          return (
            <LuminousRibbon
              key={sources[idx].label}
              path={p}
              color={sources[idx].color}
              strokeWidth={4.2}
              progress={draw}
              frame={frame}
              cometCount={1}
              cometSpeed={5.5}
              cometPhase={idx * 0.4}
              showBase={true}
              showHead={draw < 0.99}
            />
          );
        })}
      </svg>

      {/* Center Hub Sync Core Card */}
      <div
        style={{
          ...HARDWARE_CARD,
          width: 720,
          padding: "20px 28px",
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          borderColor: committed ? COLORS.green : COLORS.hairStrong,
          boxShadow: committed
            ? `0 0 36px rgba(61, 190, 122, 0.24), ${HARDWARE_CARD.boxShadow}`
            : HARDWARE_CARD.boxShadow,
          position: "relative",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", gap: 18 }}>
          <CassetteGraphic
            width={108}
            reelAngle={frame * (committed ? 9.5 : 3.5)}
            tapeProgress={committed ? 0.65 : 0.35}
            glow={committed ? 0.9 : 0.5}
          />
          <div>
            <div style={{ fontSize: 23, fontWeight: 750, color: COLORS.cream }}>
              Your Mixtape Hub
            </div>
            <div
              style={{
                display: "inline-flex",
                alignItems: "center",
                gap: 8,
                marginTop: 6,
                padding: "4px 12px",
                borderRadius: 6,
                background: COLORS.well,
                border: `1px solid ${COLORS.hair}`,
                fontFamily: FONTS.mono,
                fontSize: 13.5,
                color: COLORS.cyan,
              }}
            >
              <DeviceIcon kind="git" size={15} color={COLORS.cyan} />
              <span>git commit 4a9c2e · passkey-verified</span>
            </div>
          </div>
        </div>

        <div
          style={{
            display: "flex",
            alignItems: "center",
            gap: 9,
            fontFamily: FONTS.mono,
            fontSize: 15,
            color: synced ? COLORS.green : committed ? COLORS.amber : COLORS.muted,
          }}
        >
          <span
            style={{
              width: 10,
              height: 10,
              borderRadius: "50%",
              background: synced ? COLORS.green : committed ? COLORS.amber : COLORS.muted,
              boxShadow: synced
                ? `0 0 12px ${COLORS.green}`
                : committed
                ? `0 0 12px ${COLORS.amber}`
                : "none",
            }}
          />
          <span>{synced ? "3/3 Synced" : committed ? "Syncing…" : "Watching"}</span>
        </div>

        {/* Bottom 5-stripe exit port matching website .hub-out */}
        <div
          style={{
            position: "absolute",
            left: "50%",
            bottom: -5,
            transform: "translateX(-50%)",
            width: 30,
            height: 6,
            borderRadius: "0 0 3px 3px",
            background: STRIPE_GRADIENT,
          }}
        />
      </div>

      {/* Exact website Act 2 twisting 5-colour sine-wave braids down to 3 devices */}
      <svg width="1220" height="122" viewBox="0 0 1220 122" style={{ overflow: "visible" }}>
        {[190, 610, 1030].map((targetX, bIdx) => (
          <TwistingBraid
            key={targetX}
            x0={610}
            y0={2}
            x1={targetX}
            y1={120}
            frame={frame}
            branchIndex={bIdx}
            amp={6.5}
            burst={committed && !synced ? 1 : 0}
            opacity={committed ? 1 : 0.45}
            outT={committed && !synced ? Math.max(0, Math.min(1, syncT * 1.15 - bIdx * 0.08)) : -1}
            outLabel={bIdx === 1 ? "update #12 · skills" : undefined}
            backT={synced ? ((frame * 0.015 + bIdx * 0.31) % 1) : -1}
          />
        ))}
      </svg>

      {/* Bottom row: 3 Device cards */}
      <div
        style={{
          display: "grid",
          gridTemplateColumns: "repeat(3, 380px)",
          gap: 40,
        }}
      >
        {devices.map((dev, idx) => {
          const hit = frame >= commitFrame + 44 + idx * 6;
          return (
            <div
              key={dev.name}
              style={{
                ...HARDWARE_CARD,
                padding: "18px 22px",
                position: "relative",
                borderColor: hit ? COLORS.green : COLORS.hair,
                boxShadow: hit
                  ? `0 0 26px rgba(61, 190, 122, 0.24), ${HARDWARE_CARD.boxShadow}`
                  : HARDWARE_CARD.boxShadow,
              }}
            >
              <div
                style={{
                  position: "absolute",
                  top: -5,
                  left: "50%",
                  transform: "translateX(-50%)",
                  width: 30,
                  height: 6,
                  borderRadius: "3px 3px 0 0",
                  background: STRIPE_GRADIENT,
                }}
              />
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  marginBottom: 12,
                }}
              >
                <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
                  <DeviceIcon kind={dev.icon} size={20} color={COLORS.cream} />
                  <span style={{ fontSize: 20, fontWeight: 700, color: COLORS.cream }}>
                    {dev.name}
                  </span>
                </div>
                <span
                  style={{
                    fontFamily: FONTS.mono,
                    fontSize: 13,
                    color: hit ? COLORS.green : COLORS.muted,
                  }}
                >
                  {hit ? "● #12 synced" : "● #11"}
                </span>
              </div>
              <div style={{ display: "flex", alignItems: "center", gap: 12 }}>
                {dev.agents.map((ag) => (
                  <div
                    key={ag}
                    style={{
                      ...HARDWARE_WELL,
                      padding: "7px 11px",
                      display: "inline-flex",
                      alignItems: "center",
                      gap: 7,
                    }}
                  >
                    <AgentIcon
                      name={ag}
                      size={17}
                      color={hit ? COLORS.green : COLORS.cream}
                    />
                    <span
                      style={{
                        fontFamily: FONTS.mono,
                        fontSize: 12.5,
                        color: COLORS.soft,
                      }}
                    >
                      {ag}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
};

/**
 * Scene 3 · 02 MANAGE & PRUNE
 * "As models improve, pruning old skills and instructions is simple.
 *  Toggle them per agent or delete them once, and Mixtape cleans them up everywhere."
 */
export const SceneManagePrune: React.FC<{ durationInFrames: number }> = ({
  durationInFrames,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();

  const exitOp = interpolate(
    frame,
    [durationInFrames - 8, durationInFrames],
    [1, 0],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
  );

  const toggleOffFrame = Math.round(durationInFrames * 0.34);
  const deleteClickFrame = Math.round(durationInFrames * 0.56);
  const beamProgress = interpolate(
    frame,
    [deleteClickFrame + 4, deleteClickFrame + 40],
    [0, 1],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp", easing: Easing.inOut(Easing.cubic) }
  );

  const codexSwitch = spring({
    frame: frame - toggleOffFrame,
    fps,
    config: { damping: 16, stiffness: 220 },
  });
  const deleted = frame >= deleteClickFrame + 6;

  const machines = [
    { name: "MacBook Pro", path: "~/.claude/skills/", threshold: 0.25 },
    { name: "Linux Desktop", path: "~/.codex/skills/", threshold: 0.52 },
    { name: "Home Server", path: "~/.antigravity/", threshold: 0.78 },
  ];

  return (
    <div
      style={{
        position: "relative",
        width: "100%",
        height: "100%",
        opacity: exitOp,
        padding: "88px 90px 125px",
        display: "flex",
        flexDirection: "column",
        alignItems: "center",
        gap: 28,
      }}
    >
      <StepHeader
        step="02"
        title="Toggle Per Agent · Prune Everywhere"
        stripeColor={COLORS.orange}
        localFrame={frame}
      />

      <div
        style={{
          ...HARDWARE_CARD,
          width: 1480,
          padding: "28px 34px",
          display: "flex",
          flexDirection: "column",
          gap: 18,
          position: "relative",
          overflow: "hidden",
        }}
      >
        {/* Row 1: Per-agent pill switches */}
        <div
          style={{
            ...HARDWARE_WELL,
            padding: "20px 24px",
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            borderLeft: `4px solid ${COLORS.red}`,
          }}
        >
          <div>
            <div style={{ display: "flex", alignItems: "center", gap: 12 }}>
              <span style={{ fontSize: 24, fontWeight: 700, color: COLORS.cream }}>
                code-review
              </span>
              <span
                style={{
                  fontFamily: FONTS.mono,
                  fontSize: 14,
                  color: COLORS.muted,
                  padding: "3px 10px",
                  borderRadius: 6,
                  background: COLORS.surface,
                }}
              >
                SKILL.md
              </span>
            </div>
            <div style={{ fontSize: 16, color: COLORS.muted, marginTop: 4 }}>
              Toggle per harness — only active where you want it
            </div>
          </div>

          <div style={{ display: "flex", alignItems: "center", gap: 22 }}>
            {[
              { name: "Claude Code", on: true, anim: 0 },
              { name: "Codex", on: false, anim: codexSwitch },
              { name: "Antigravity", on: true, anim: 0 },
            ].map((ag) => {
              const isCodex = ag.name === "Codex";
              const thumbX = isCodex ? interpolate(ag.anim, [0, 1], [26, 4]) : 26;
              const isOn = isCodex ? ag.anim < 0.5 : true;
              return (
                <div
                  key={ag.name}
                  style={{
                    display: "flex",
                    alignItems: "center",
                    gap: 12,
                    padding: "10px 16px",
                    borderRadius: 10,
                    background: COLORS.surface,
                    border: `1px solid ${isOn ? COLORS.hairStrong : COLORS.hair}`,
                  }}
                >
                  <span
                    style={{
                      fontSize: 17,
                      fontWeight: 600,
                      color: isOn ? COLORS.cream : COLORS.muted,
                    }}
                  >
                    {ag.name}
                  </span>
                  <div
                    style={{
                      width: 52,
                      height: 28,
                      borderRadius: 99,
                      background: isOn ? COLORS.cyan : "#1A1920",
                      border: `1px solid ${isOn ? COLORS.cyan : COLORS.hairStrong}`,
                      position: "relative",
                      boxShadow: isOn
                        ? `0 0 12px ${COLORS.cyan}55`
                        : "inset 0 2px 4px rgba(0,0,0,0.6)",
                    }}
                  >
                    <div
                      style={{
                        position: "absolute",
                        top: 3,
                        left: thumbX,
                        width: 20,
                        height: 20,
                        borderRadius: "50%",
                        background: COLORS.cream,
                        boxShadow: "0 2px 4px rgba(0,0,0,0.45)",
                      }}
                    />
                  </div>
                </div>
              );
            })}
          </div>
        </div>

        {/* Row 2: Stale instruction pruned once */}
        <div
          style={{
            ...HARDWARE_WELL,
            padding: "20px 24px",
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            borderLeft: `4px solid ${deleted ? COLORS.muted : COLORS.problem}`,
            opacity: deleted ? 0.54 : 1,
          }}
        >
          <div>
            <div style={{ display: "flex", alignItems: "center", gap: 12 }}>
              <span
                style={{
                  fontSize: 24,
                  fontWeight: 700,
                  color: deleted ? COLORS.muted : COLORS.cream,
                  textDecoration: deleted ? "line-through" : "none",
                }}
              >
                legacy-prompt-hacks
              </span>
              <span
                style={{
                  fontFamily: FONTS.mono,
                  fontSize: 14,
                  color: deleted ? COLORS.green : COLORS.problem,
                  padding: "3px 10px",
                  borderRadius: 6,
                  background: deleted
                    ? "rgba(61,190,122,0.14)"
                    : "rgba(255,107,96,0.14)",
                }}
              >
                {deleted ? "removed · undo in git" : "stale instruction · 6 months old"}
              </span>
            </div>
            <div style={{ fontSize: 16, color: COLORS.muted, marginTop: 4 }}>
              No longer needed on newer models — delete once to keep context lean
            </div>
          </div>

          <div
            style={{
              ...KEYCAP_STYLE,
              padding: "12px 24px",
              borderColor: deleted ? COLORS.green : COLORS.problem,
              background: deleted
                ? "rgba(61,190,122,0.18)"
                : "linear-gradient(180deg, #3D1F22 0%, #271316 100%)",
              transform:
                frame >= deleteClickFrame && frame < deleteClickFrame + 7
                  ? "translateY(3px)"
                  : "none",
            }}
          >
            <span
              style={{
                fontFamily: FONTS.mono,
                fontSize: 17,
                fontWeight: 600,
                color: deleted ? COLORS.green : COLORS.problem,
              }}
            >
              {deleted ? "✓ Pruned everywhere" : "Delete once"}
            </span>
          </div>
        </div>

        {/* Bottom Matrix with website's 5-stripe scanner beam + cream center core */}
        <div
          style={{
            position: "relative",
            marginTop: 8,
            display: "grid",
            gridTemplateColumns: "repeat(3, 1fr)",
            gap: 20,
            paddingTop: 12,
          }}
        >
          {machines.map((m) => {
            const clean = beamProgress >= m.threshold;
            return (
              <div
                key={m.name}
                style={{
                  ...HARDWARE_WELL,
                  padding: "20px 22px",
                  borderColor: clean ? COLORS.green : COLORS.hairStrong,
                  display: "flex",
                  flexDirection: "column",
                  gap: 10,
                }}
              >
                <div
                  style={{
                    display: "flex",
                    justifyContent: "space-between",
                    alignItems: "center",
                  }}
                >
                  <span style={{ fontSize: 20, fontWeight: 700, color: COLORS.cream }}>
                    {m.name}
                  </span>
                  <span
                    style={{
                      fontFamily: FONTS.mono,
                      fontSize: 13.5,
                      padding: "3px 10px",
                      borderRadius: 6,
                      background: clean ? COLORS.green : "rgba(255,107,96,0.14)",
                      color: clean ? COLORS.tape : COLORS.problem,
                      fontWeight: 600,
                    }}
                  >
                    {clean ? "cleaned" : "stale copy"}
                  </span>
                </div>
                <div
                  style={{
                    fontFamily: FONTS.mono,
                    fontSize: 14,
                    color: COLORS.muted,
                  }}
                >
                  {m.path}
                  <span
                    style={{
                      color: clean ? COLORS.green : COLORS.problem,
                      textDecoration: clean ? "line-through" : "none",
                    }}
                  >
                    legacy-prompt-hacks.md
                  </span>
                </div>
              </div>
            );
          })}

          {beamProgress > 0 && beamProgress < 1 && (
            <div
              style={{
                position: "absolute",
                top: 0,
                bottom: -8,
                left: `${beamProgress * 100}%`,
                width: 30,
                display: "flex",
                gap: 2,
                transform: "translateX(-50%)",
                pointerEvents: "none",
              }}
            >
              {STRIPES.map((col) => (
                <div
                  key={col}
                  style={{
                    flex: 1,
                    background: col,
                    boxShadow: `0 0 16px ${col}`,
                    borderRadius: 2,
                  }}
                />
              ))}
              {/* Cream core highlight matching website .beam::after */}
              <div
                style={{
                  position: "absolute",
                  top: 0,
                  bottom: 0,
                  left: "50%",
                  width: 2.5,
                  marginLeft: -1.25,
                  background: COLORS.cream,
                  boxShadow: "0 0 14px 3px rgba(255, 244, 220, 0.55)",
                }}
              />
            </div>
          )}
        </div>
      </div>
    </div>
  );
};

/**
 * Scene 4 · 03 SECRETS
 * "Your MCP keys never touch git or agent configs; they stay encrypted in your hub's keystore."
 */
export const SceneSecrets: React.FC<{ durationInFrames: number }> = ({
  durationInFrames,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();

  const exitOp = interpolate(
    frame,
    [durationInFrames - 8, durationInFrames],
    [1, 0],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
  );

  const pullStart = Math.round(durationInFrames * 0.28);
  const pullProgress = interpolate(frame, [pullStart, pullStart + 36], [0, 1], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
    easing: Easing.inOut(Easing.cubic),
  });
  const locked = pullProgress > 0.88;
  const lockPop = spring({
    frame: frame - (pullStart + 32),
    fps,
    config: { damping: 14, stiffness: 190 },
  });

  const configs = [
    { file: "Claude Code · MCP", keyName: "GITHUB_TOKEN=ghp_9xK2..." },
    { file: "Codex · MCP", keyName: "LINEAR_API_KEY=lin_7bQ..." },
    { file: "Antigravity · MCP", keyName: "STRIPE_SECRET=sk_live_..." },
  ];

  const extractPaths = React.useMemo(
    () =>
      [56, 180, 304].map((y) =>
        sampleCubic({ x: 0, y }, { x: 75, y }, { x: 75, y: 180 }, { x: 150, y: 180 }, 40)
      ),
    []
  );

  return (
    <div
      style={{
        position: "relative",
        width: "100%",
        height: "100%",
        opacity: exitOp,
        padding: "88px 90px 125px",
        display: "flex",
        flexDirection: "column",
        alignItems: "center",
        gap: 34,
      }}
    >
      <StepHeader
        step="03"
        title="MCP Secrets Stay Secured"
        stripeColor={COLORS.green}
        localFrame={frame}
      />

      <div
        style={{
          display: "grid",
          gridTemplateColumns: "620px 150px 640px",
          alignItems: "center",
          marginTop: 12,
        }}
      >
        <div style={{ display: "flex", flexDirection: "column", gap: 18 }}>
          {configs.map((c, idx) => (
            <div
              key={c.file}
              style={{
                ...HARDWARE_CARD,
                padding: "20px 24px",
                borderColor: locked ? COLORS.green : COLORS.problem,
              }}
            >
              <div
                style={{
                  display: "flex",
                  justifyContent: "space-between",
                  marginBottom: 10,
                }}
              >
                <span
                  style={{
                    fontFamily: FONTS.mono,
                    fontSize: 17,
                    fontWeight: 600,
                    color: COLORS.cream,
                  }}
                >
                  {c.file}
                </span>
                <span
                  style={{
                    fontFamily: FONTS.mono,
                    fontSize: 13.5,
                    color: locked ? COLORS.green : COLORS.problem,
                  }}
                >
                  {locked ? "✓ isolated · never exposed" : "! secret exposed"}
                </span>
              </div>

              <div
                style={{
                  ...HARDWARE_WELL,
                  padding: "12px 16px",
                  fontFamily: FONTS.mono,
                  fontSize: 16,
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                }}
              >
                {locked ? (
                  <span style={{ color: COLORS.cyan }}>
                    url = "https://hub.ts.net/gateway/mcp"
                  </span>
                ) : (
                  <span
                    style={{
                      color: COLORS.problem,
                      opacity: 1 - pullProgress * 0.85,
                      transform: `translateX(${pullProgress * 120}px)`,
                    }}
                  >
                    {c.keyName}
                  </span>
                )}
                {idx === 2 && locked && (
                  <span style={{ color: COLORS.green, fontSize: 13 }}>
                    walled off
                  </span>
                )}
              </div>
            </div>
          ))}
        </div>

        {/* Luminous cream-shined extraction paths */}
        <svg width="150" height="360" viewBox="0 0 150 360" style={{ overflow: "visible" }}>
          {extractPaths.map((p, idx) => (
            <LuminousRibbon
              key={idx}
              path={p}
              color={locked ? COLORS.green : COLORS.cyan}
              strokeWidth={4.2}
              progress={Math.max(0.15, pullProgress)}
              frame={frame}
              cometCount={1}
              cometSpeed={5.2}
              cometPhase={idx * 0.45}
              showBase={true}
              showHead={pullProgress > 0.05 && pullProgress < 0.95}
            />
          ))}
        </svg>

        {/* Right: Recessed Hub Keystore Vault */}
        <div
          style={{
            ...HARDWARE_CARD,
            padding: "34px 36px",
            borderColor: locked ? COLORS.green : COLORS.hairStrong,
            boxShadow: locked
              ? `0 0 44px rgba(61, 190, 122, 0.28), ${HARDWARE_CARD.boxShadow}`
              : HARDWARE_CARD.boxShadow,
            display: "flex",
            flexDirection: "column",
            alignItems: "center",
            gap: 20,
          }}
        >
          <div
            style={{
              width: 96,
              height: 96,
              borderRadius: "50%",
              background: locked ? "rgba(61,190,122,0.16)" : COLORS.well,
              border: `2.5px solid ${locked ? COLORS.green : COLORS.hairStrong}`,
              display: "flex",
              alignItems: "center",
              justifyContent: "center",
              transform: `scale(${locked ? interpolate(lockPop, [0, 1], [1.14, 1]) : 1})`,
              boxShadow: locked ? `0 0 28px rgba(61,190,122,0.45)` : "none",
            }}
          >
            <DeviceIcon
              kind="lock"
              size={44}
              color={locked ? COLORS.green : COLORS.amber}
            />
          </div>

          <div style={{ textAlign: "center" }}>
            <div
              style={{
                fontFamily: FONTS.display,
                fontSize: 34,
                color: COLORS.cream,
                letterSpacing: "0.04em",
              }}
            >
              HUB KEYSTORE
            </div>
            <div
              style={{
                fontFamily: FONTS.mono,
                fontSize: 15,
                color: locked ? COLORS.green : COLORS.muted,
                marginTop: 6,
              }}
            >
              {locked
                ? "Encrypted · Never exposed to other services"
                : "Securing MCP secrets…"}
            </div>
          </div>

          <div
            style={{
              width: "100%",
              display: "flex",
              flexDirection: "column",
              gap: 10,
            }}
          >
            {["GITHUB_TOKEN", "LINEAR_API_KEY", "STRIPE_SECRET"].map((k, i) => {
              const arrived = pullProgress > 0.72 + i * 0.06;
              return (
                <div
                  key={k}
                  style={{
                    ...HARDWARE_WELL,
                    padding: "11px 16px",
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    opacity: arrived ? 1 : 0.25,
                  }}
                >
                  <span style={{ fontFamily: FONTS.mono, fontSize: 15, color: COLORS.cream }}>
                    {k}
                  </span>
                  <span style={{ fontFamily: FONTS.mono, fontSize: 13.5, color: COLORS.green }}>
                    ●●●●●●●● · age-encrypted
                  </span>
                </div>
              );
            })}
          </div>
        </div>
      </div>
    </div>
  );
};

/**
 * Scene 5 · 04 SWITCH IN SECONDS
 * "Switch harnesses or machines in seconds — bringing your skills, rules, memory, hooks, and MCPs in a single command."
 */
export const SceneSwitchSeconds: React.FC<{ durationInFrames: number }> = ({
  durationInFrames,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();

  const exitOp = interpolate(
    frame,
    [durationInFrames - 8, durationInFrames],
    [1, 0],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
  );

  const fullCmd = "curl -fsSL https://hub.ts.net/install | sh -s -- pair-8x4k";
  const typedLen = Math.floor(
    interpolate(frame, [6, 50], [0, fullCmd.length], {
      extrapolateLeft: "clamp",
      extrapolateRight: "clamp",
    })
  );

  const deckIn = spring({
    frame: frame - 18,
    fps,
    config: { damping: 18, stiffness: 150 },
  });

  const syncT = interpolate(frame, [44, 118], [0, 1], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
    easing: Easing.out(Easing.cubic),
  });
  const secondsDisplay = (syncT * 3.2).toFixed(1);
  const done = syncT >= 0.99;

  const reelAngle =
    frame < 44
      ? frame * 2
      : frame < 118
      ? 88 + (frame - 44) * 22
      : 88 + 74 * 22 + (frame - 118) * 3.5;

  return (
    <div
      style={{
        position: "relative",
        width: "100%",
        height: "100%",
        opacity: exitOp,
        padding: "86px 90px 125px",
        display: "flex",
        flexDirection: "column",
        alignItems: "center",
        gap: 28,
      }}
    >
      <StepHeader
        step="04"
        title="New Machine or Harness in Seconds"
        stripeColor={COLORS.cyan}
        localFrame={frame}
      />

      <div
        style={{
          ...HARDWARE_WELL,
          width: 1180,
          padding: "18px 26px",
          borderColor: COLORS.cyan,
          display: "flex",
          alignItems: "center",
          gap: 14,
          boxShadow: "0 0 28px rgba(62, 198, 224, 0.18), inset 0 2px 8px rgba(0,0,0,0.8)",
        }}
      >
        <span style={{ fontFamily: FONTS.mono, fontSize: 22, color: COLORS.green }}>$</span>
        <span style={{ fontFamily: FONTS.mono, fontSize: 22, color: COLORS.cream }}>
          {fullCmd.slice(0, typedLen)}
          <span
            style={{
              display: "inline-block",
              width: 11,
              height: 24,
              background: COLORS.cyan,
              marginLeft: 4,
              verticalAlign: "-3px",
              opacity: frame % 16 < 9 ? 1 : 0,
            }}
          />
        </span>
      </div>

      <div
        style={{
          ...HARDWARE_CARD,
          width: 1260,
          padding: "30px 38px",
          display: "grid",
          gridTemplateColumns: "390px 1fr",
          gap: 44,
          alignItems: "center",
          borderColor: done ? COLORS.green : COLORS.hairStrong,
          boxShadow: done
            ? `0 0 40px rgba(61, 190, 122, 0.25), ${HARDWARE_CARD.boxShadow}`
            : HARDWARE_CARD.boxShadow,
        }}
      >
        <div
          style={{
            display: "flex",
            flexDirection: "column",
            alignItems: "center",
            gap: 18,
          }}
        >
          <div
            style={{
              ...HARDWARE_WELL,
              padding: "24px 28px",
              borderRadius: 14,
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              gap: 14,
              width: "100%",
            }}
          >
            <div style={{ opacity: deckIn, transform: `scale(${interpolate(deckIn, [0, 1], [0.94, 1])})` }}>
              <CassetteGraphic
                width={260}
                reelAngle={reelAngle}
                tapeProgress={0.15 + syncT * 0.72}
                glow={done ? 0.95 : 0.6}
              />
            </div>
            <div
              style={{
                display: "flex",
                alignItems: "center",
                gap: 12,
                fontFamily: FONTS.mono,
                fontSize: 16,
                color: done ? COLORS.green : COLORS.amber,
              }}
            >
              <span>{done ? "▶ READY" : "⏩ FF SYNCING"}</span>
              <span style={{ color: COLORS.hairStrong }}>·</span>
              <span
                style={{
                  fontSize: 28,
                  fontWeight: 700,
                  color: COLORS.cream,
                  fontVariantNumeric: "tabular-nums",
                }}
              >
                {secondsDisplay}s
              </span>
            </div>
          </div>

          <div
            style={{
              display: "flex",
              alignItems: "center",
              gap: 10,
              fontFamily: FONTS.mono,
              fontSize: 15,
              color: COLORS.soft,
            }}
          >
            <DeviceIcon kind="laptop" size={20} color={COLORS.cyan} />
            <span>Brand-New MacBook · 5 agents ready</span>
          </div>
        </div>

        <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
          {CAPABILITIES.map((cap, idx) => {
            const trackT = interpolate(
              syncT,
              [idx * 0.1, Math.min(1, 0.55 + idx * 0.1)],
              [0, 1],
              { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
            );
            const trackDone = trackT >= 0.99;
            return (
              <div key={cap.name} style={{ display: "flex", flexDirection: "column", gap: 7 }}>
                <div
                  style={{
                    display: "flex",
                    justifyContent: "space-between",
                    alignItems: "center",
                  }}
                >
                  <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
                    <span
                      style={{
                        width: 14,
                        height: 5,
                        borderRadius: 2,
                        background: cap.color,
                        boxShadow: `0 0 8px ${cap.color}`,
                      }}
                    />
                    <span style={{ fontSize: 20, fontWeight: 700, color: COLORS.cream }}>
                      {cap.name}
                    </span>
                    <span style={{ fontFamily: FONTS.mono, fontSize: 14, color: COLORS.muted }}>
                      {cap.file}
                    </span>
                  </div>
                  <span
                    style={{
                      fontFamily: FONTS.mono,
                      fontSize: 14.5,
                      color: trackDone ? COLORS.green : COLORS.soft,
                    }}
                  >
                    {trackDone ? "✓ synced" : `${Math.round(trackT * 100)}%`}
                  </span>
                </div>
                <div
                  style={{
                    ...HARDWARE_WELL,
                    height: 14,
                    borderRadius: 99,
                    overflow: "hidden",
                    padding: 2,
                    position: "relative",
                  }}
                >
                  <div
                    style={{
                      width: `${trackT * 100}%`,
                      height: "100%",
                      borderRadius: 99,
                      background: `linear-gradient(180deg, #FFF4DC 0%, ${cap.color} 32%, ${cap.color} 100%)`,
                      boxShadow: `0 0 12px ${cap.color}`,
                    }}
                  />
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
};
