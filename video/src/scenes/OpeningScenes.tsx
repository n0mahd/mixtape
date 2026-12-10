import React from "react";
import { Easing, interpolate, spring, useCurrentFrame, useVideoConfig } from "remotion";
import {
  AgentIcon,
  AgentName,
  CassetteGraphic,
  DeviceIcon,
} from "../components/MixtapeGraphics";
import { LuminousRibbon, sampleCubic, samplePolyline } from "../components/TapeEngine";
import {
  CAPABILITIES,
  COLORS,
  FONTS,
  HARDWARE_CARD,
  HARDWARE_WELL,
  KEYCAP_STYLE,
  STRIPES,
} from "../theme";

/**
 * Scene 0 · HOOK (Calm, iconic, faithful to mixtapeai.dev Act 1 hero)
 * "Today, we're introducing Mixtape — one place for your complete AI agent setup, with zero vendor lock-in."
 * Composed cassette on the right, reels spin smoothly into motion, and the 5 website-exact
 * luminous cream-shined ribbons unspool cleanly from its 5 stripes into the 5 capability lanes.
 */
export const SceneHook: React.FC<{ durationInFrames: number }> = ({
  durationInFrames,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();

  // Calm, confident entrance — zero cartoon slam or goofy tilt
  const copyIn = spring({
    frame: frame - 4,
    fps,
    config: { damping: 20, stiffness: 110 },
  });
  const deckIn = spring({
    frame: frame - 8,
    fps,
    config: { damping: 20, stiffness: 105 },
  });

  // Smooth reel engagement & steady analog playback
  const reelAngle = interpolate(frame, [0, 18], [0, 26], {
    extrapolateRight: "extend",
  }) + Math.max(0, frame - 18) * 3.8;
  const tapeProgress = interpolate(frame, [0, durationInFrames], [0.22, 0.56], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
  });

  // 5 luminous specular ribbons draw cleanly out of the cassette's 5 stripes into the 5 lanes
  const ribbonDraw = interpolate(frame, [14, 72], [0, 1], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
    easing: Easing.out(Easing.cubic),
  });

  // Exact hero ribbon paths in the right deck SVG coordinate space (820 x 520)
  // Cassette sits at x=12, y=135, width=370 (height=240.5 -> scale = 1.85)
  // Inside cassette viewBox(0..200, 0..130): stripes end at x=181 -> 12 + 181*1.85 = 346.8
  // Stripe centers y = 28.25 + i*6 -> 135 + (28.25 + i*6)*1.85 = 187.3 + i*11.1
  const heroPaths = React.useMemo(() => {
    return STRIPES.map((_, i) => {
      const sx = 346;
      const sy = 187.3 + i * 11.1;
      const lx = 505;
      const ly = 114 + i * 74;
      const k = (lx - sx - 16) * 0.55;
      // Short straight exit from cassette -> smooth S-curve -> straight run under lane label
      const cubic = sampleCubic(
        { x: sx + 16, y: sy },
        { x: sx + 16 + k, y: sy },
        { x: lx - k, y: ly },
        { x: lx, y: ly },
        48
      );
      return samplePolyline([
        { x: sx - 4, y: sy },
        { x: sx + 16, y: sy },
        ...cubic.pts.slice(1),
        { x: 820, y: ly },
      ]);
    });
  }, []);

  const exitOp = interpolate(
    frame,
    [durationInFrames - 8, durationInFrames],
    [1, 0],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
  );

  const trustItems = [
    "Zero vendor lock-in",
    "Self-hosted",
    "Git-backed",
    "Open source",
  ];

  return (
    <div
      style={{
        position: "relative",
        width: "100%",
        height: "100%",
        opacity: exitOp,
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        padding: "0 110px 70px",
      }}
    >
      <div
        style={{
          width: "100%",
          maxWidth: 1680,
          display: "grid",
          gridTemplateColumns: "740px 840px",
          alignItems: "center",
          justifyContent: "space-between",
          gap: 60,
        }}
      >
        {/* LEFT: Editorial brand lockup matching mixtapeai.dev Act 1 */}
        <div
          style={{
            display: "flex",
            flexDirection: "column",
            opacity: copyIn,
            transform: `translateY(${interpolate(copyIn, [0, 1], [16, 0])}px)`,
          }}
        >
          <div
            style={{
              fontFamily: FONTS.mono,
              fontSize: 16,
              fontWeight: 500,
              letterSpacing: "0.28em",
              color: COLORS.red,
              textShadow: "0 0 12px rgba(255, 68, 54, 0.48)",
              marginBottom: 16,
            }}
          >
            RECORD ONCE · PLAY EVERYWHERE
          </div>

          <h1
            style={{
              margin: 0,
              fontFamily: FONTS.display,
              fontSize: 96,
              lineHeight: 0.96,
              letterSpacing: "0.04em",
              color: COLORS.cream,
              textShadow: "0 0 24px rgba(255, 244, 220, 0.22)",
            }}
          >
            MIXTAPE
          </h1>

          <p
            style={{
              margin: "24px 0 0",
              fontFamily: FONTS.ui,
              fontSize: 38,
              fontWeight: 700,
              lineHeight: 1.18,
              letterSpacing: "-0.025em",
              color: COLORS.cream,
              maxWidth: 660,
            }}
          >
            One setup for every AI agent, on every machine.
          </p>

          <p
            style={{
              margin: "16px 0 0",
              fontFamily: FONTS.ui,
              fontSize: 23,
              lineHeight: 1.45,
              color: COLORS.soft,
              maxWidth: 600,
            }}
          >
            One private git repo, carried into each agent’s own files — with zero vendor lock-in.
          </p>

          {/* Clean understated trust strip matching mixtapeai.dev */}
          <div
            style={{
              marginTop: 34,
              paddingTop: 20,
              borderTop: `1px solid ${COLORS.hair}`,
              display: "flex",
              flexWrap: "wrap",
              gap: "12px 28px",
              fontFamily: FONTS.mono,
              fontSize: 16,
              color: COLORS.soft,
            }}
          >
            {trustItems.map((item, idx) => {
              const tOp = interpolate(frame, [26 + idx * 10, 42 + idx * 10], [0, 1], {
                extrapolateLeft: "clamp",
                extrapolateRight: "clamp",
              });
              return (
                <div
                  key={item}
                  style={{
                    display: "inline-flex",
                    alignItems: "center",
                    gap: 10,
                    opacity: tOp,
                  }}
                >
                  <span
                    style={{
                      width: 8,
                      height: 8,
                      border: `1.5px solid ${idx === 0 ? COLORS.cyan : COLORS.cream}`,
                      borderRadius: 2,
                    }}
                  />
                  <span style={{ color: idx === 0 ? COLORS.cream : COLORS.soft }}>
                    {item}
                  </span>
                </div>
              );
            })}
          </div>
        </div>

        {/* RIGHT: Exact Mixtape Cassette Deck with 5 luminous specular ribbons */}
        <div
          style={{
            position: "relative",
            width: 840,
            height: 520,
            opacity: deckIn,
            transform: `translateY(${interpolate(deckIn, [0, 1], [14, 0])}px)`,
          }}
        >
          {/* 5 luminous specular ribbons + comets emerging from the cassette stripes */}
          <svg
            width="840"
            height="520"
            viewBox="0 0 840 520"
            style={{ position: "absolute", inset: 0, overflow: "visible" }}
          >
            {heroPaths.map((p, idx) => (
              <LuminousRibbon
                key={STRIPES[idx]}
                path={p}
                color={STRIPES[idx]}
                strokeWidth={5.5}
                progress={ribbonDraw}
                frame={frame}
                cometCount={2}
                cometSpeed={6.4}
                cometPhase={idx * 0.65}
                showBase={false}
                showHead={true}
              />
            ))}
          </svg>

          {/* The Mixtape Cassette */}
          <div style={{ position: "absolute", left: 12, top: 135 }}>
            <CassetteGraphic
              width={370}
              reelAngle={reelAngle}
              tapeProgress={tapeProgress}
              stripeReveal={1}
              glow={0.85}
            />
          </div>

          {/* 5 Capability Lane Labels riding cleanly above each luminous ribbon */}
          {CAPABILITIES.map((cap, idx) => {
            const laneOp = interpolate(
              frame,
              [34 + idx * 7, 50 + idx * 7],
              [0, 1],
              { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
            );
            const ly = 114 + idx * 74;
            return (
              <div
                key={cap.name}
                style={{
                  position: "absolute",
                  left: 524,
                  top: ly - 34,
                  display: "flex",
                  alignItems: "baseline",
                  gap: 10,
                  opacity: laneOp,
                  transform: `translateX(${interpolate(laneOp, [0, 1], [10, 0])}px)`,
                  whiteSpace: "nowrap",
                }}
              >
                <span
                  style={{
                    fontFamily: FONTS.ui,
                    fontSize: 21,
                    fontWeight: 700,
                    color: COLORS.cream,
                  }}
                >
                  {cap.name}
                </span>
                <span style={{ color: COLORS.hairStrong }}>·</span>
                <span
                  style={{
                    fontFamily: FONTS.mono,
                    fontSize: 16,
                    color: COLORS.muted,
                  }}
                >
                  {cap.file}
                </span>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
};

/**
 * Scene 1 · MENTAL MODEL
 * "Keep your skills, instructions, memory, hooks, MCP servers, and more in one private hub —
 *  and bring them to any harness like Claude Code, Codex, or Antigravity, on any machine from macOS to Linux."
 */
export const SceneMentalModel: React.FC<{ durationInFrames: number }> = ({
  durationInFrames,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();

  const enter = spring({ frame, fps, config: { damping: 18, stiffness: 130 } });
  const exitOp = interpolate(
    frame,
    [durationInFrames - 8, durationInFrames],
    [1, 0],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
  );

  const activeCapIdx = Math.min(
    4,
    Math.floor(
      interpolate(frame, [12, 105], [0, 5], {
        extrapolateLeft: "clamp",
        extrapolateRight: "clamp",
      })
    )
  );

  const fanProgress = interpolate(frame, [48, 118], [0, 1], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
    easing: Easing.out(Easing.cubic),
  });

  const ribbonPaths = React.useMemo(() => {
    return CAPABILITIES.map((_, idx) => {
      const yStart = 436 + idx * 62;
      const yEnd = 355 + idx * 86;
      return sampleCubic(
        { x: 718, y: yStart },
        { x: 905, y: yStart },
        { x: 935, y: yEnd },
        { x: 1120, y: yEnd },
        64
      );
    });
  }, []);

  const harnesses: { id: AgentName; label: string; highlightAt: number }[] = [
    { id: "claude", label: "Claude Code", highlightAt: 138 },
    { id: "codex", label: "Codex", highlightAt: 158 },
    { id: "antigravity", label: "Antigravity", highlightAt: 175 },
    { id: "cursor", label: "Cursor", highlightAt: 188 },
    { id: "opencode", label: "OpenCode", highlightAt: 195 },
    { id: "pi", label: "Pi + 9 more", highlightAt: 202 },
  ];

  const osCards: { label: string; sub: string; icon: "laptop" | "desktop" | "server"; at: number }[] = [
    { label: "macOS", sub: "Apple Silicon & Intel", icon: "laptop", at: 205 },
    { label: "Linux", sub: "Desktops & VPS", icon: "server", at: 222 },
    { label: "Windows", sub: "PCs & WSL", icon: "desktop", at: 238 },
  ];

  return (
    <div
      style={{
        position: "relative",
        width: "100%",
        height: "100%",
        opacity: exitOp,
        padding: "110px 80px 130px",
        display: "flex",
        alignItems: "center",
        justifyContent: "space-between",
      }}
    >
      {/* 5 luminous specular ribbons with cream shine + comets */}
      <svg
        width="1920"
        height="1080"
        viewBox="0 0 1920 1080"
        style={{ position: "absolute", inset: 0, pointerEvents: "none" }}
      >
        {ribbonPaths.map((p, idx) => (
          <LuminousRibbon
            key={CAPABILITIES[idx].name}
            path={p}
            color={CAPABILITIES[idx].color}
            strokeWidth={5.2}
            progress={fanProgress}
            frame={frame}
            cometCount={1}
            cometSpeed={6.5}
            cometPhase={idx * 0.55}
            showBase={true}
            showHead={fanProgress < 0.99}
          />
        ))}
      </svg>

      {/* LEFT: Private Hub Deck */}
      <div
        style={{
          ...HARDWARE_CARD,
          width: 638,
          padding: "28px 30px 26px",
          transform: `translateX(${interpolate(enter, [0, 1], [-40, 0])}px)`,
          opacity: enter,
          zIndex: 5,
        }}
      >
        <div
          style={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            marginBottom: 22,
          }}
        >
          <div>
            <div
              style={{
                fontFamily: FONTS.mono,
                fontSize: 14,
                letterSpacing: "0.14em",
                color: COLORS.cyan,
                marginBottom: 4,
              }}
            >
              ONE PRIVATE HUB
            </div>
            <div
              style={{
                fontFamily: FONTS.display,
                fontSize: 32,
                color: COLORS.cream,
                letterSpacing: "0.03em",
              }}
            >
              YOUR SETUP ON TAPE
            </div>
          </div>
          <CassetteGraphic
            width={154}
            reelAngle={frame * 4.6}
            tapeProgress={0.42 + Math.sin(frame * 0.03) * 0.1}
            highlightStripe={frame < 120 ? activeCapIdx : -1}
            glow={0.75}
          />
        </div>

        <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
          {CAPABILITIES.map((cap, idx) => {
            const lit = frame >= 10 + idx * 16;
            const isCurrent = frame < 130 && activeCapIdx === idx;
            return (
              <div
                key={cap.name}
                style={{
                  ...HARDWARE_WELL,
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  padding: "11px 16px",
                  borderColor: isCurrent ? cap.color : COLORS.hair,
                  boxShadow: isCurrent
                    ? `0 0 18px ${cap.color}33, inset 0 1px 0 rgba(255,244,220,0.08)`
                    : HARDWARE_WELL.boxShadow,
                  opacity: lit ? 1 : 0.34,
                }}
              >
                <div style={{ display: "flex", alignItems: "center", gap: 14 }}>
                  <span
                    style={{
                      width: 22,
                      height: 6,
                      borderRadius: 3,
                      background: cap.color,
                      boxShadow: lit ? `0 0 10px ${cap.color}` : "none",
                    }}
                  />
                  <span style={{ fontSize: 20, fontWeight: 700, color: COLORS.cream }}>
                    {cap.name}
                  </span>
                </div>
                <span
                  style={{
                    fontFamily: FONTS.mono,
                    fontSize: 15,
                    color: COLORS.muted,
                  }}
                >
                  {cap.file}
                </span>
              </div>
            );
          })}
          <div
            style={{
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              padding: "6px 8px 0",
              fontFamily: FONTS.mono,
              fontSize: 14,
              color: COLORS.muted,
            }}
          >
            <span>+ subagents · slash commands · cookies · artifacts</span>
            <span style={{ color: COLORS.green }}>● git-backed</span>
          </div>
        </div>
      </div>

      {/* RIGHT: Harnesses & Machines */}
      <div
        style={{
          width: 720,
          display: "flex",
          flexDirection: "column",
          gap: 24,
          zIndex: 5,
        }}
      >
        <div
          style={{
            ...HARDWARE_CARD,
            padding: "24px 28px",
            opacity: interpolate(frame, [58, 82], [0, 1], {
              extrapolateLeft: "clamp",
              extrapolateRight: "clamp",
            }),
            transform: `translateX(${interpolate(frame, [58, 82], [36, 0], {
              extrapolateLeft: "clamp",
              extrapolateRight: "clamp",
            })}px)`,
          }}
        >
          <div
            style={{
              display: "flex",
              justifyContent: "space-between",
              alignItems: "center",
              marginBottom: 18,
            }}
          >
            <span
              style={{
                fontFamily: FONTS.mono,
                fontSize: 14,
                letterSpacing: "0.14em",
                color: COLORS.amber,
              }}
            >
              PLAYS ON ANY HARNESS
            </span>
            <span
              style={{
                fontFamily: FONTS.mono,
                fontSize: 13.5,
                color: COLORS.muted,
              }}
            >
              native config files
            </span>
          </div>

          <div
            style={{
              display: "grid",
              gridTemplateColumns: "repeat(2, 1fr)",
              gap: 12,
            }}
          >
            {harnesses.map((h, i) => {
              const pop = spring({
                frame: frame - (72 + i * 7),
                fps,
                config: { damping: 16, stiffness: 170 },
              });
              const active = frame >= h.highlightAt && frame <= h.highlightAt + 24;
              return (
                <div
                  key={h.label}
                  style={{
                    ...KEYCAP_STYLE,
                    display: "flex",
                    alignItems: "center",
                    gap: 14,
                    padding: "14px 18px",
                    opacity: pop,
                    transform: `scale(${interpolate(pop, [0, 1], [0.92, 1])})`,
                    borderColor: active ? COLORS.cream : "#3C3A48",
                    boxShadow: active
                      ? `0 0 22px rgba(255, 244, 220, 0.25), ${KEYCAP_STYLE.boxShadow}`
                      : KEYCAP_STYLE.boxShadow,
                  }}
                >
                  <AgentIcon
                    name={h.id}
                    size={26}
                    color={active ? COLORS.cyan : COLORS.cream}
                  />
                  <span style={{ fontSize: 20, fontWeight: 650, color: COLORS.cream }}>
                    {h.label}
                  </span>
                  <span
                    style={{
                      marginLeft: "auto",
                      width: 8,
                      height: 8,
                      borderRadius: "50%",
                      background: COLORS.green,
                      boxShadow: `0 0 8px ${COLORS.green}`,
                    }}
                  />
                </div>
              );
            })}
          </div>
        </div>

        <div
          style={{
            display: "grid",
            gridTemplateColumns: "1fr 1fr 1fr",
            gap: 14,
            opacity: interpolate(frame, [175, 200], [0, 1], {
              extrapolateLeft: "clamp",
              extrapolateRight: "clamp",
            }),
            transform: `translateY(${interpolate(frame, [175, 200], [22, 0], {
              extrapolateLeft: "clamp",
              extrapolateRight: "clamp",
            })}px)`,
          }}
        >
          {osCards.map((os) => {
            const lit = frame >= os.at;
            return (
              <div
                key={os.label}
                style={{
                  ...HARDWARE_CARD,
                  padding: "16px 16px",
                  display: "flex",
                  alignItems: "center",
                  gap: 12,
                  borderColor: lit ? COLORS.green : COLORS.hairStrong,
                  boxShadow: lit
                    ? `0 0 24px rgba(61, 190, 122, 0.22), ${HARDWARE_CARD.boxShadow}`
                    : HARDWARE_CARD.boxShadow,
                }}
              >
                <div
                  style={{
                    ...HARDWARE_WELL,
                    width: 42,
                    height: 42,
                    flexShrink: 0,
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "center",
                  }}
                >
                  <DeviceIcon kind={os.icon} size={22} color={COLORS.cream} />
                </div>
                <div style={{ minWidth: 0 }}>
                  <div style={{ fontSize: 19, fontWeight: 700, color: COLORS.cream }}>
                    {os.label}
                  </div>
                  <div
                    style={{
                      fontFamily: FONTS.mono,
                      fontSize: 12,
                      color: COLORS.muted,
                      whiteSpace: "nowrap",
                    }}
                  >
                    {os.sub}
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
};
