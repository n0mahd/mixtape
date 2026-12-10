import React from "react";
import { interpolate, spring, staticFile, useCurrentFrame, useVideoConfig } from "remotion";
import { COLORS, FONTS, HARDWARE_WELL, KEYCAP_STYLE, STRIPE_GRADIENT } from "../theme";
import { CAPTIONS, FPS, TOTAL_FRAMES } from "../timing";
import { CassetteMark } from "./MixtapeGraphics";

export const FontsLoader: React.FC = () => {
  const css = `
    @font-face {
      font-family: "Alfa Slab One";
      src: url("${staticFile("fonts/alfa-slab-one.woff2")}") format("woff2");
      font-weight: 400;
      font-style: normal;
      font-display: block;
    }
    @font-face {
      font-family: "Inter";
      src: url("${staticFile("fonts/inter.woff2")}") format("woff2");
      font-weight: 400 900;
      font-style: normal;
      font-display: block;
    }
    @font-face {
      font-family: "IBM Plex Mono";
      src: url("${staticFile("fonts/ibm-plex-mono-400.woff2")}") format("woff2");
      font-weight: 400;
      font-style: normal;
      font-display: block;
    }
    @font-face {
      font-family: "IBM Plex Mono";
      src: url("${staticFile("fonts/ibm-plex-mono-500.woff2")}") format("woff2");
      font-weight: 500;
      font-style: normal;
      font-display: block;
    }
    * { box-sizing: border-box; }
  `;
  return <style dangerouslySetInnerHTML={{ __html: css }} />;
};

const formatTimecode = (frame: number): string => {
  const totalSec = Math.floor(frame / FPS);
  const mins = Math.floor(totalSec / 60);
  const secs = totalSec % 60;
  const f = frame % FPS;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(mins)}:${pad(secs)}:${pad(f)}`;
};

export const StudioBackdrop: React.FC<{
  showHud?: boolean;
  actLabel?: string;
  children: React.ReactNode;
}> = ({ showHud = true, actLabel = "PLAY", children }) => {
  const frame = useCurrentFrame();
  const progress = Math.min(1, frame / Math.max(1, TOTAL_FRAMES - 1));
  const ledPulse = 0.45 + 0.55 * Math.abs(Math.sin((frame / FPS) * Math.PI * 1.4));

  return (
    <div
      style={{
        position: "relative",
        width: 1920,
        height: 1080,
        overflow: "hidden",
        background:
          "radial-gradient(ellipse 85% 75% at 50% 42%, #1C1A24 0%, #100F14 58%, #09080B 100%)",
        color: COLORS.ink,
        fontFamily: FONTS.ui,
      }}
    >
      {/* Subtle 80s Tactile Studio micro-dot grid */}
      <div
        style={{
          position: "absolute",
          inset: 0,
          backgroundImage:
            "radial-gradient(rgba(255, 244, 220, 0.065) 1.25px, transparent 1.25px)",
          backgroundSize: "24px 24px",
          pointerEvents: "none",
        }}
      />

      {/* Subtle architectural perspective grid lines */}
      <div
        style={{
          position: "absolute",
          inset: 0,
          backgroundImage:
            "linear-gradient(rgba(255, 244, 220, 0.025) 1px, transparent 1px), linear-gradient(90deg, rgba(255, 244, 220, 0.025) 1px, transparent 1px)",
          backgroundSize: "96px 96px",
          pointerEvents: "none",
        }}
      />

      {/* Top 5px continuous five-stripe brand trim */}
      <div
        style={{
          position: "absolute",
          top: 0,
          left: 0,
          right: 0,
          height: 6,
          background: STRIPE_GRADIENT,
          boxShadow: "0 2px 18px rgba(255, 184, 0, 0.22)",
          zIndex: 40,
        }}
      />

      {/* Scene content */}
      <div style={{ position: "relative", width: "100%", height: "100%", zIndex: 10 }}>
        {children}
      </div>

      {/* Persistent subtle top chrome HUD (on walkthrough scenes) */}
      {showHud && (
        <>
          <div
            style={{
              position: "absolute",
              top: 30,
              left: 48,
              display: "flex",
              alignItems: "center",
              gap: 12,
              zIndex: 35,
              opacity: 0.9,
            }}
          >
            <CassetteMark size={34} reelAngle={frame * 3.5} />
            <span
              style={{
                fontFamily: FONTS.display,
                fontSize: 22,
                letterSpacing: "0.06em",
                color: COLORS.cream,
                textShadow: "0 0 12px rgba(255, 244, 220, 0.25)",
              }}
            >
              MIXTAPE
            </span>
          </div>

          <div
            style={{
              position: "absolute",
              top: 28,
              right: 48,
              zIndex: 35,
              display: "flex",
              alignItems: "center",
              gap: 14,
              padding: "9px 18px 11px",
              borderRadius: 999,
              background: "rgba(10, 10, 12, 0.84)",
              border: `1px solid ${COLORS.hairStrong}`,
              boxShadow: "0 8px 24px rgba(0,0,0,0.45)",
              fontFamily: FONTS.mono,
              fontSize: 15,
              overflow: "hidden",
            }}
          >
            <span
              style={{
                width: 9,
                height: 9,
                borderRadius: "50%",
                background: COLORS.red,
                opacity: ledPulse,
                boxShadow: `0 0 10px ${COLORS.red}`,
              }}
            />
            <span style={{ color: COLORS.cream, fontWeight: 500, letterSpacing: "0.05em" }}>
              {formatTimecode(frame)}
            </span>
            <span style={{ color: COLORS.hairStrong }}>|</span>
            <span style={{ color: COLORS.muted, fontSize: 13.5, letterSpacing: "0.06em" }}>
              {actLabel}
            </span>
            <div
              style={{
                position: "absolute",
                left: 16,
                right: 16,
                bottom: 3,
                height: 2.5,
                borderRadius: 2,
                background: COLORS.hair,
                overflow: "hidden",
              }}
            >
              <div
                style={{
                  width: `${progress * 100}%`,
                  height: "100%",
                  background: STRIPE_GRADIENT,
                }}
              />
            </div>
          </div>
        </>
      )}

      {/* Subtle 80s CRT scanlines overlay across entire frame */}
      <div
        style={{
          position: "absolute",
          inset: 0,
          background:
            "repeating-linear-gradient(180deg, rgba(0, 0, 0, 0.16) 0px, rgba(0, 0, 0, 0.16) 1px, transparent 1px, transparent 4px)",
          pointerEvents: "none",
          zIndex: 45,
        }}
      />

      {/* Subtle vignette */}
      <div
        style={{
          position: "absolute",
          inset: 0,
          boxShadow: "inset 0 0 130px rgba(0, 0, 0, 0.62)",
          pointerEvents: "none",
          zIndex: 44,
        }}
      />
    </div>
  );
};

export const StepHeader: React.FC<{
  step: string;
  title: string;
  stripeColor: string;
  localFrame: number;
}> = ({ step, title, stripeColor, localFrame }) => {
  const { fps } = useVideoConfig();
  const enter = spring({ frame: localFrame, fps, config: { damping: 16, stiffness: 180 } });
  const y = interpolate(enter, [0, 1], [-18, 0]);

  return (
    <div
      style={{
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        gap: 18,
        transform: `translateY(${y}px)`,
        opacity: enter,
      }}
    >
      <div
        style={{
          ...KEYCAP_STYLE,
          display: "inline-flex",
          alignItems: "center",
          gap: 10,
          padding: "8px 16px",
        }}
      >
        <span
          style={{
            width: 14,
            height: 5,
            borderRadius: 2,
            background: stripeColor,
            boxShadow: `0 0 10px ${stripeColor}`,
          }}
        />
        <span
          style={{
            fontFamily: FONTS.mono,
            fontSize: 20,
            fontWeight: 500,
            color: COLORS.cream,
            letterSpacing: "0.08em",
          }}
        >
          {step}
        </span>
      </div>
      <h2
        style={{
          margin: 0,
          fontFamily: FONTS.display,
          fontSize: 42,
          letterSpacing: "0.03em",
          color: COLORS.cream,
          textShadow: "0 2px 18px rgba(255, 244, 220, 0.16)",
        }}
      >
        {title.toUpperCase()}
      </h2>
    </div>
  );
};

export const CaptionBar: React.FC = () => {
  const frame = useCurrentFrame();
  const active = CAPTIONS.find((c) => frame >= c.startFrame && frame <= c.endFrame + 2);
  if (!active) return null;

  const fadeIn = interpolate(frame, [active.startFrame, active.startFrame + 4], [0, 1], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
  });
  const fadeOut = interpolate(frame, [active.endFrame - 2, active.endFrame + 2], [1, 0], {
    extrapolateLeft: "clamp",
    extrapolateRight: "clamp",
  });
  const op = Math.min(fadeIn, fadeOut);
  const y = interpolate(fadeIn, [0, 1], [6, 0]);

  return (
    <div
      style={{
        position: "absolute",
        left: 0,
        right: 0,
        bottom: 34,
        display: "flex",
        justifyContent: "center",
        zIndex: 50,
        pointerEvents: "none",
      }}
    >
      <div
        style={{
          ...HARDWARE_WELL,
          background: "rgba(10, 10, 13, 0.90)",
          border: `1px solid ${COLORS.hairStrong}`,
          borderRadius: 12,
          padding: "12px 26px",
          opacity: op,
          transform: `translateY(${y}px)`,
          boxShadow: "0 12px 32px rgba(0, 0, 0, 0.68)",
        }}
      >
        <span
          style={{
            fontFamily: FONTS.ui,
            fontSize: 28,
            fontWeight: 600,
            color: COLORS.cream,
            letterSpacing: "-0.01em",
            lineHeight: 1.25,
          }}
        >
          {active.text}
        </span>
      </div>
    </div>
  );
};
