import React from "react";
import { Easing, interpolate, spring, useCurrentFrame, useVideoConfig } from "remotion";
import {
  AgentIcon,
  AgentName,
  CassetteGraphic,
} from "../components/MixtapeGraphics";
import { WebsiteHubCoreReel } from "../components/TapeEngine";
import {
  COLORS,
  FONTS,
  HARDWARE_CARD,
  HARDWARE_WELL,
  KEYCAP_STYLE,
  STRIPE_GRADIENT,
} from "../theme";

/**
 * Scene 6 · BELIEF + EXACT WEBSITE HUB CORE REEL
 * "Models will keep changing. Your workflow shouldn't start over. Own your setup. Record once, play everywhere."
 */
export const SceneBelief: React.FC<{ durationInFrames: number }> = ({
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

  const p1 = 0;
  const p2 = Math.round(durationInFrames * 0.25);
  const p3 = Math.round(durationInFrames * 0.56);
  const p4 = Math.round(durationInFrames * 0.72);

  const s1 = spring({ frame: frame - p1, fps, config: { damping: 18, stiffness: 150 } });
  const s2 = spring({ frame: frame - p2, fps, config: { damping: 18, stiffness: 150 } });
  const s3 = spring({ frame: frame - p3, fps, config: { damping: 16, stiffness: 165 } });
  const s4 = spring({ frame: frame - p4, fps, config: { damping: 16, stiffness: 165 } });

  const stage: 0 | 1 | 2 = frame < p2 ? 0 : frame < p3 ? 1 : 2;
  const reelDraw = interpolate(frame, [0, 44], [0.25, 1], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
    easing: Easing.out(Easing.cubic),
  });

  return (
    <div
      style={{
        position: "relative",
        width: "100%",
        height: "100%",
        opacity: exitOp,
        padding: "100px 110px 140px",
        display: "grid",
        gridTemplateColumns: "1fr 480px",
        alignItems: "center",
        gap: 60,
      }}
    >
      {/* Left: Bold Editorial Kinetic Typography */}
      <div style={{ display: "flex", flexDirection: "column", gap: 22 }}>
        <div
          style={{
            fontFamily: FONTS.ui,
            fontSize: 54,
            fontWeight: 700,
            color: COLORS.muted,
            letterSpacing: "-0.02em",
            opacity: s1,
            transform: `translateY(${interpolate(s1, [0, 1], [20, 0])}px)`,
          }}
        >
          Models will keep changing.
        </div>

        <div
          style={{
            fontFamily: FONTS.ui,
            fontSize: 58,
            fontWeight: 800,
            color: COLORS.cream,
            letterSpacing: "-0.025em",
            lineHeight: 1.1,
            opacity: s2,
            transform: `translateY(${interpolate(s2, [0, 1], [20, 0])}px)`,
          }}
        >
          Your workflow shouldn’t start over.
        </div>

        <div
          style={{
            marginTop: 14,
            fontFamily: FONTS.display,
            fontSize: 74,
            letterSpacing: "0.03em",
            color: COLORS.cyan,
            textShadow: "0 0 28px rgba(62, 198, 224, 0.35)",
            opacity: s3,
            transform: `scale(${interpolate(s3, [0, 1], [0.94, 1])})`,
            transformOrigin: "left center",
          }}
        >
          OWN YOUR SETUP.
        </div>

        <div
          style={{
            marginTop: 12,
            display: "inline-flex",
            flexDirection: "column",
            gap: 12,
            opacity: s4,
            transform: `translateY(${interpolate(s4, [0, 1], [16, 0])}px)`,
          }}
        >
          <div
            style={{
              width: 560,
              height: 6,
              borderRadius: 3,
              background: STRIPE_GRADIENT,
              boxShadow: "0 0 18px rgba(255, 184, 0, 0.35)",
            }}
          />
          <div
            style={{
              fontFamily: FONTS.mono,
              fontSize: 28,
              fontWeight: 500,
              letterSpacing: "0.22em",
              color: COLORS.cream,
            }}
          >
            RECORD ONCE · PLAY EVERYWHERE
          </div>
        </div>
      </div>

      {/* Right: Exact Hub Core Reel from the bottom of mixtapeai.dev */}
      <div
        style={{
          display: "flex",
          flexDirection: "column",
          alignItems: "center",
          gap: 14,
          opacity: s1,
        }}
      >
        <WebsiteHubCoreReel
          size={420}
          frame={frame}
          stage={stage}
          drawProgress={reelDraw}
        />
        <div
          style={{
            fontFamily: FONTS.mono,
            fontSize: 17,
            color: COLORS.muted,
            letterSpacing: "0.04em",
          }}
        >
          <strong style={{ color: COLORS.cream, fontWeight: 600 }}>
            {stage === 0 ? "commit" : stage === 1 ? "sign" : "sync"}
          </strong>
          {" · "}
          {stage === 0
            ? "git tree pinned"
            : stage === 1
            ? "passkey verified"
            : "machines updated"}
        </div>
      </div>
    </div>
  );
};

/**
 * Scene 7 · FREE, OPEN SOURCE & CTA (No subscription pitch — crisp, confident close)
 * "Mixtape is free, open source, self-hosted, and works offline. Get started at mixtapeai.dev."
 */
export const SceneCTA: React.FC<{ durationInFrames: number }> = ({
  durationInFrames,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();

  const enter = spring({ frame, fps, config: { damping: 18, stiffness: 145 } });
  const exitOp = interpolate(
    frame,
    [durationInFrames - 8, durationInFrames],
    [1, 0],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
  );

  const pillars = [
    { label: "Free & Open Source", color: COLORS.red },
    { label: "Self-Hosted", color: COLORS.orange },
    { label: "Works Offline", color: COLORS.green },
  ];

  const agents: AgentName[] = [
    "claude",
    "codex",
    "antigravity",
    "cursor",
    "opencode",
    "pi",
    "gemini",
    "copilot",
    "t3",
  ];

  return (
    <div
      style={{
        position: "relative",
        width: "100%",
        height: "100%",
        opacity: exitOp,
        display: "flex",
        flexDirection: "column",
        alignItems: "center",
        justifyContent: "center",
        gap: 28,
        paddingBottom: 70,
      }}
    >
      {/* Clean understated pillars */}
      <div
        style={{
          display: "flex",
          alignItems: "center",
          gap: 18,
          opacity: enter,
          transform: `translateY(${interpolate(enter, [0, 1], [12, 0])}px)`,
        }}
      >
        {pillars.map((pill, i) => {
          const p = spring({
            frame: frame - i * 8,
            fps,
            config: { damping: 16, stiffness: 170 },
          });
          return (
            <div
              key={pill.label}
              style={{
                ...KEYCAP_STYLE,
                padding: "11px 22px",
                display: "inline-flex",
                alignItems: "center",
                gap: 10,
                opacity: p,
              }}
            >
              <span
                style={{
                  width: 12,
                  height: 4.5,
                  borderRadius: 2,
                  background: pill.color,
                  boxShadow: `0 0 10px ${pill.color}`,
                }}
              />
              <span
                style={{
                  fontFamily: FONTS.mono,
                  fontSize: 17,
                  fontWeight: 500,
                  color: COLORS.cream,
                }}
              >
                {pill.label}
              </span>
            </div>
          );
        })}
      </div>

      {/* Glowing Retro URL Faceplate */}
      <div
        style={{
          ...HARDWARE_CARD,
          padding: "38px 82px",
          border: `2px solid ${COLORS.cyan}`,
          boxShadow:
            "0 0 56px rgba(62, 198, 224, 0.25), 0 24px 64px rgba(0,0,0,0.7)",
          display: "flex",
          flexDirection: "column",
          alignItems: "center",
          gap: 18,
          position: "relative",
          overflow: "hidden",
          opacity: enter,
          transform: `scale(${interpolate(enter, [0, 1], [0.94, 1])})`,
        }}
      >
        <div
          style={{
            position: "absolute",
            top: 0,
            left: 0,
            right: 0,
            height: 7,
            background: STRIPE_GRADIENT,
          }}
        />
        <div
          style={{
            fontFamily: FONTS.mono,
            fontSize: 76,
            fontWeight: 500,
            color: COLORS.cream,
            letterSpacing: "0.02em",
            textShadow: "0 0 24px rgba(255, 244, 220, 0.28)",
          }}
        >
          mixtapeai.dev
        </div>
        <div
          style={{
            ...HARDWARE_WELL,
            padding: "12px 26px",
            fontFamily: FONTS.mono,
            fontSize: 20,
            color: COLORS.cyan,
          }}
        >
          mixtapeai.dev/download · github.com/n0mahd/mixtape
        </div>
      </div>

      {/* Agent dock row */}
      <div
        style={{
          display: "flex",
          alignItems: "center",
          gap: 22,
          marginTop: 4,
          opacity: 0.85 * enter,
        }}
      >
        {agents.map((ag) => (
          <div
            key={ag}
            style={{
              ...HARDWARE_WELL,
              width: 50,
              height: 50,
              borderRadius: 12,
              display: "flex",
              alignItems: "center",
              justifyContent: "center",
            }}
          >
            <AgentIcon name={ag} size={23} color={COLORS.cream} />
          </div>
        ))}
      </div>
    </div>
  );
};

/**
 * Scene 8 · END CARD
 * Iconic Mixtape cassette centered cleanly, reels decelerate smoothly to a mechanical stop.
 */
export const SceneEndCard: React.FC<{ durationInFrames: number }> = ({
  durationInFrames,
}) => {
  const frame = useCurrentFrame();
  const { fps } = useVideoConfig();

  const enter = spring({ frame, fps, config: { damping: 18, stiffness: 120 } });
  const scale = interpolate(enter, [0, 1], [0.9, 1]);

  const decelT = interpolate(frame, [0, durationInFrames * 0.72], [0, 1], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
    easing: Easing.out(Easing.quad),
  });
  const reelAngle = decelT * 240;

  const wordmarkOp = interpolate(
    frame,
    [8, 22, durationInFrames - 26, durationInFrames - 12],
    [0, 1, 1, 0],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp" }
  );

  const soloScale = interpolate(
    frame,
    [durationInFrames - 26, durationInFrames - 8],
    [1, 1.06],
    { extrapolateLeft: "clamp", extrapolateRight: "clamp", easing: Easing.out(Easing.cubic) }
  );

  return (
    <div
      style={{
        position: "relative",
        width: "100%",
        height: "100%",
        display: "flex",
        flexDirection: "column",
        alignItems: "center",
        justifyContent: "center",
      }}
    >
      <div
        style={{
          position: "absolute",
          width: 720,
          height: 460,
          borderRadius: "50%",
          background:
            "radial-gradient(circle, rgba(62, 198, 224, 0.14) 0%, rgba(255, 184, 0, 0.08) 45%, transparent 72%)",
          filter: "blur(24px)",
          pointerEvents: "none",
        }}
      />

      <div
        style={{
          display: "flex",
          flexDirection: "column",
          alignItems: "center",
          gap: 32,
          transform: `scale(${scale * soloScale})`,
          opacity: enter,
        }}
      >
        <CassetteGraphic
          width={440}
          reelAngle={reelAngle}
          tapeProgress={0.52}
          glow={0.95}
        />

        <div
          style={{
            display: "flex",
            flexDirection: "column",
            alignItems: "center",
            gap: 12,
            opacity: wordmarkOp,
          }}
        >
          <div
            style={{
              fontFamily: FONTS.display,
              fontSize: 82,
              lineHeight: 1,
              letterSpacing: "0.06em",
              color: COLORS.cream,
              textShadow: "0 0 26px rgba(255, 244, 220, 0.28)",
            }}
          >
            MIXTAPE
          </div>
          <div
            style={{
              fontFamily: FONTS.mono,
              fontSize: 20,
              letterSpacing: "0.24em",
              color: COLORS.red,
              textShadow: "0 0 12px rgba(255, 68, 54, 0.45)",
            }}
          >
            RECORD ONCE · PLAY EVERYWHERE
          </div>
          <div
            style={{
              fontFamily: FONTS.mono,
              fontSize: 22,
              color: COLORS.soft,
              marginTop: 4,
            }}
          >
            mixtapeai.dev
          </div>
        </div>
      </div>

      <div
        style={{
          position: "absolute",
          bottom: 0,
          left: 0,
          right: 0,
          height: 6,
          background: STRIPE_GRADIENT,
          opacity: 0.85,
        }}
      />
    </div>
  );
};
