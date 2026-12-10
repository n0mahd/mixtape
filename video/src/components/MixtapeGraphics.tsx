import React from "react";
import { COLORS, FONTS, STRIPES } from "../theme";

export interface CassetteProps {
  width?: number;
  reelAngle?: number;
  tapeProgress?: number; // 0 = full left, 1 = full right
  stripeReveal?: number; // 0..1 width of stripes
  glow?: number; // 0..1 ambient retro glow
  highlightStripe?: number; // -1 for all normal, 0..4 to glow one
  style?: React.CSSProperties;
}

/**
 * Exact Mixtape cassette graphic from mixtapeai.dev (viewBox 0 0 200 130)
 * enhanced with independently animated reels, magnetic tape packs, and glowing stripes.
 */
export const CassetteGraphic: React.FC<CassetteProps> = ({
  width = 360,
  reelAngle = 0,
  tapeProgress = 0.35,
  stripeReveal = 1,
  glow = 0.7,
  highlightStripe = -1,
  style,
}) => {
  const height = (width / 200) * 130;
  const packL = 15.2 - tapeProgress * 5.0;
  const packR = 10.2 + tapeProgress * 5.0;
  const clipId = React.useId();

  return (
    <svg
      width={width}
      height={height}
      viewBox="0 0 200 130"
      style={{
        overflow: "visible",
        filter:
          glow > 0
            ? `drop-shadow(0 0 ${10 * glow}px rgba(62, 198, 224, ${0.38 * glow})) drop-shadow(0 0 ${28 * glow}px rgba(255, 184, 0, ${0.22 * glow})) drop-shadow(0 18px 34px rgba(0,0,0,0.65))`
            : "drop-shadow(0 18px 34px rgba(0,0,0,0.65))",
        ...style,
      }}
    >
      <defs>
        <clipPath id={clipId}>
          <rect x="52" y="62" width="96" height="30" rx="15" />
        </clipPath>
      </defs>

      {/* Subtle dark backing behind outer frame */}
      <rect x="3" y="3" width="194" height="124" rx="16" fill="#0D0C10" />

      {/* Outer cyan and inner yellow retro double outlines */}
      <rect
        x="3"
        y="3"
        width="194"
        height="124"
        rx="16"
        fill="none"
        stroke="#3EC6E0"
        strokeWidth="4"
      />
      <rect
        x="11"
        y="11"
        width="178"
        height="108"
        rx="11"
        fill="none"
        stroke="#FFD12E"
        strokeWidth="4"
      />

      {/* Warm cream cassette label */}
      <rect x="19" y="19" width="162" height="92" rx="7" fill="#FFF4DC" />

      {/* Five iconic cassette stripes */}
      {STRIPES.map((col, idx) => {
        const y = 26 + idx * 6;
        const active = highlightStripe === -1 || highlightStripe === idx;
        return (
          <rect
            key={col}
            x="19"
            y={y}
            width={Math.max(0, Math.min(1, stripeReveal)) * 162}
            height="4.5"
            fill={col}
            opacity={active ? 1 : 0.25}
          />
        );
      })}

      {/* Dark tape window */}
      <rect x="52" y="62" width="96" height="30" rx="15" fill="#0A0A0C" />

      {/* Animated magnetic tape packs inside window */}
      <g clipPath={`url(#${clipId})`}>
        <circle cx="75" cy="77" r={packL} fill="#2E2320" />
        <circle
          cx="75"
          cy="77"
          r={packL - 1.4}
          fill="none"
          stroke="#493933"
          strokeWidth="0.6"
          strokeDasharray="2 3"
        />
        <circle cx="125" cy="77" r={packR} fill="#2E2320" />
        <circle
          cx="125"
          cy="77"
          r={packR - 1.4}
          fill="none"
          stroke="#493933"
          strokeWidth="0.6"
          strokeDasharray="2 3"
        />
        {/* Magnetic tape bridge visible between spools */}
        <line
          x1="75"
          y1="88"
          x2="125"
          y2="88"
          stroke="#3D2E2A"
          strokeWidth="1.5"
        />
      </g>

      {/* Left spinning reel */}
      <g transform={`rotate(${reelAngle} 75 77)`}>
        <circle cx="75" cy="77" r="10" fill="#FFF4DC" />
        <circle cx="75" cy="77" r="3.5" fill="#0A0A0C" />
        <circle cx="75" cy="70.4" r="1.6" fill="#0A0A0C" />
        <circle cx="80.7" cy="80.3" r="1.6" fill="#0A0A0C" />
        <circle cx="69.3" cy="80.3" r="1.6" fill="#0A0A0C" />
      </g>

      {/* Right spinning reel */}
      <g transform={`rotate(${reelAngle} 125 77)`}>
        <circle cx="125" cy="77" r="10" fill="#FFF4DC" />
        <circle cx="125" cy="77" r="3.5" fill="#0A0A0C" />
        <circle cx="125" cy="70.4" r="1.6" fill="#0A0A0C" />
        <circle cx="130.7" cy="80.3" r="1.6" fill="#0A0A0C" />
        <circle cx="119.3" cy="80.3" r="1.6" fill="#0A0A0C" />
      </g>

      {/* Bottom trapezoid tape-head cutout */}
      <path d="M58 111l7-11h70l7 11z" fill="#0A0A0C" />
      {/* Tiny alignment screw holes inside head cutout */}
      <circle cx="75" cy="106.5" r="1.6" fill="#2A282E" />
      <circle cx="125" cy="106.5" r="1.6" fill="#2A282E" />
    </svg>
  );
};

/** Compact cassette mark for headers and HUD badges */
export const CassetteMark: React.FC<{ size?: number; reelAngle?: number }> = ({
  size = 36,
  reelAngle = 0,
}) => (
  <svg width={size} height={size} viewBox="0 0 64 64">
    <rect x="5" y="13" width="54" height="38" rx="5" fill="#FFF4DC" />
    <rect x="5" y="16" width="54" height="2.6" fill="#FF4436" />
    <rect x="5" y="19.3" width="54" height="2.6" fill="#FF8A1F" />
    <rect x="5" y="22.6" width="54" height="2.6" fill="#FFB800" />
    <rect x="5" y="25.9" width="54" height="2.6" fill="#3DBE7A" />
    <rect x="5" y="29.2" width="54" height="2.6" fill="#3EC6E0" />
    <rect x="17" y="35" width="30" height="10" rx="5" fill="#0A0A0C" />
    <g transform={`rotate(${reelAngle} 24.5 40)`}>
      <circle cx="24.5" cy="40" r="3.2" fill="#FFF4DC" />
      <circle cx="24.5" cy="38.2" r="0.8" fill="#0A0A0C" />
    </g>
    <g transform={`rotate(${reelAngle} 39.5 40)`}>
      <circle cx="39.5" cy="40" r="3.2" fill="#FFF4DC" />
      <circle cx="39.5" cy="38.2" r="0.8" fill="#0A0A0C" />
    </g>
  </svg>
);

/**
 * Exact rotating Hub Core reel from mixtapeai.dev footer
 */
export const HubCoreReel: React.FC<{
  size?: number;
  angle?: number;
  stage?: 0 | 1 | 2;
  opacity?: number;
}> = ({ size = 260, angle = 0, stage = 0, opacity = 1 }) => {
  const ticks = Array.from({ length: 36 }, (_, i) => i * 10);
  const arcId = React.useId();

  return (
    <svg
      width={size}
      height={size}
      viewBox="-136 -136 272 272"
      style={{ opacity, overflow: "visible" }}
    >
      <defs>
        <path id={arcId} d="M-121 0A121 121 0 0 0 121 0" />
      </defs>
      {/* Five coloured concentric subtle tape tracks */}
      {STRIPES.map((col, idx) => (
        <circle
          key={col}
          r={56 + idx * 6.5}
          fill="none"
          stroke={col}
          strokeWidth="2.8"
          strokeOpacity="0.62"
          strokeDasharray={`${28 + idx * 10} ${12 + idx * 3}`}
          transform={`rotate(${angle * (idx % 2 === 0 ? 0.55 : -0.45) + idx * 35})`}
        />
      ))}
      <circle r="106" fill="none" stroke="#45424C" strokeWidth="1.4" />
      <circle
        r="106"
        fill="none"
        stroke="#2A282E"
        strokeWidth="1"
        strokeDasharray="2 6"
      />
      <g transform={`rotate(${angle * 0.25})`}>
        {ticks.map((deg) => (
          <rect
            key={deg}
            x="-0.8"
            y="-104"
            width="1.6"
            height={deg % 30 === 0 ? 7 : 3.5}
            fill={deg % 30 === 0 ? "#CFCAD5" : "#55515E"}
            transform={`rotate(${deg})`}
          />
        ))}
      </g>
      <text
        textAnchor="middle"
        dy="4"
        style={{
          fontFamily: FONTS.mono,
          fontSize: 11.5,
          letterSpacing: "0.09em",
        }}
      >
        <textPath href={`#${arcId}`} startOffset="50%">
          <tspan fill={stage === 0 ? COLORS.cream : COLORS.muted}>commit</tspan>
          <tspan fill={COLORS.muted}> · </tspan>
          <tspan fill={stage === 1 ? COLORS.cream : COLORS.muted}>sign</tspan>
          <tspan fill={COLORS.muted}> · </tspan>
          <tspan fill={stage === 2 ? COLORS.cream : COLORS.muted}>sync</tspan>
        </textPath>
      </text>
      {/* Spinning cream sprocket hub */}
      <g transform={`rotate(${angle})`}>
        <circle r="40" fill="#FFF4DC" />
        <circle cy="-23" r="8.5" fill="#0A0A0C" />
        <circle cx="19.9" cy="11.5" r="8.5" fill="#0A0A0C" />
        <circle cx="-19.9" cy="11.5" r="8.5" fill="#0A0A0C" />
        <path
          d="M0-40v6M34.6-20l-5.2 3M34.6 20l-5.2-3M0 40v-6M-34.6 20l5.2-3M-34.6-20l5.2 3"
          stroke="#0A0A0C"
          strokeWidth="2.4"
          strokeLinecap="round"
        />
      </g>
      <rect
        x="-42"
        y="-11"
        width="84"
        height="22"
        rx="5"
        fill="#0A0A0C"
        stroke="#45424C"
        strokeWidth="1.2"
      />
      <text
        y="3.8"
        textAnchor="middle"
        fill="#FFF4DC"
        style={{ fontFamily: FONTS.mono, fontSize: 10, fontWeight: 500 }}
      >
        mxtp hub
      </text>
    </svg>
  );
};

export type AgentName =
  | "claude"
  | "codex"
  | "antigravity"
  | "cursor"
  | "opencode"
  | "pi"
  | "gemini"
  | "copilot"
  | "t3";

export const AgentIcon: React.FC<{
  name: AgentName;
  size?: number;
  color?: string;
}> = ({ name, size = 24, color = COLORS.cream }) => {
  switch (name) {
    case "claude":
      return (
        <svg width={size} height={size} viewBox="0 0 256 257" style={{ color }}>
          <path
            fill="currentColor"
            d="m50.228 170.321 50.357-28.257.843-2.463-.843-1.361h-2.462l-8.426-.518-28.775-.778-24.952-1.037-24.175-1.296-6.092-1.297L0 125.796l.583-3.759 5.12-3.434 7.324.648 16.202 1.101 24.304 1.685 17.629 1.037 26.118 2.722h4.148l.583-1.685-1.426-1.037-1.101-1.037-25.147-17.045-27.22-18.017-14.258-10.37-7.713-5.25-3.888-4.925-1.685-10.758 7-7.713 9.397.649 2.398.648 9.527 7.323 20.35 15.75L94.817 91.9l3.889 3.24 1.555-1.102.195-.777-1.75-2.917-14.453-26.118-15.425-26.572-6.87-11.018-1.814-6.61c-.648-2.723-1.102-4.991-1.102-7.778l7.972-10.823L71.42 0 82.05 1.426l4.472 3.888 6.61 15.101 10.694 23.786 16.591 32.34 4.861 9.592 2.592 8.879.973 2.722h1.685v-1.556l1.36-18.211 2.528-22.36 2.463-28.776.843-8.1 4.018-9.722 7.971-5.25 6.222 2.981 5.12 7.324-.713 4.73-3.046 19.768-5.962 30.98-3.889 20.739h2.268l2.593-2.593 10.499-13.934 17.628-22.036 7.778-8.749 9.073-9.657 5.833-4.601h11.018l8.1 12.055-3.628 12.443-11.342 14.388-9.398 12.184-13.48 18.147-8.426 14.518.778 1.166 2.01-.194 30.46-6.481 16.462-2.982 19.637-3.37 8.88 4.148.971 4.213-3.5 8.62-20.998 5.184-24.628 4.926-36.682 8.685-.454.324.519.648 16.526 1.555 7.065.389h17.304l32.21 2.398 8.426 5.574 5.055 6.805-.843 5.184-12.962 6.611-17.498-4.148-40.83-9.721-14-3.5h-1.944v1.167l11.666 11.406 21.387 19.314 26.767 24.887 1.36 6.157-3.434 4.86-3.63-.518-23.526-17.693-9.073-7.972-20.545-17.304h-1.36v1.814l4.73 6.935 25.017 37.59 1.296 11.536-1.814 3.76-6.481 2.268-7.13-1.297-14.647-20.544-15.1-23.138-12.185-20.739-1.49.843-7.194 77.448-3.37 3.953-7.778 2.981-6.48-4.925-3.436-7.972 3.435-15.749 4.148-20.544 3.37-16.333 3.046-20.285 1.815-6.74-.13-.454-1.49.194-15.295 20.999-23.267 31.433-18.406 19.702-4.407 1.75-7.648-3.954.713-7.064 4.277-6.286 25.47-32.405 15.36-20.092 9.917-11.6-.065-1.686h-.583L44.07 198.125l-12.055 1.555-5.185-4.86.648-7.972 2.463-2.593 20.35-13.999-.064.065Z"
          />
        </svg>
      );
    case "codex":
      return (
        <svg width={size} height={size} viewBox="100 100 411 411" style={{ color }}>
          <path
            fill="currentColor"
            fillRule="evenodd"
            clipRule="evenodd"
            d="M252.794 108.802C289.191 99.0484 326.265 110.305 351.148 135.135C385.113 126.072 422.85 134.862 449.492 161.505C476.136 188.149 484.925 225.888 475.862 259.85V259.854C500.696 284.735 511.95 321.81 502.198 358.207C492.447 394.602 464.161 421.084 430.215 430.217C421.083 464.162 394.603 492.448 358.206 502.199C321.812 511.951 284.734 500.693 259.852 475.864C225.887 484.927 188.15 476.137 161.507 449.495C134.864 422.851 126.073 385.111 135.136 351.149C110.304 326.266 99.0496 289.192 108.801 252.795C118.552 216.4 146.84 189.918 180.784 180.785C189.917 146.841 216.396 118.553 252.794 108.802ZM374.292 407.145C374.292 411.271 372.092 415.086 368.517 417.148L283.723 466.102C302.487 480.585 327.555 486.459 352.217 479.852C386.997 470.532 410.068 439.312 410.555 405.006V317.717C410.555 315.08 409.125 312.621 406.843 311.303L374.292 292.509V407.145ZM251.868 415.897C248.296 417.959 243.893 417.959 240.317 415.897L155.526 366.942C152.366 390.436 159.811 415.08 177.866 433.136H177.863C203.325 458.594 241.896 462.962 271.85 446.232L347.449 402.586C349.735 401.268 351.148 398.8 351.148 396.163V358.579L251.868 415.897ZM368.602 220.628C366.319 219.309 363.474 219.318 361.191 220.637L328.641 239.431L427.921 296.749C431.496 298.811 433.697 302.627 433.697 306.752V404.661C455.622 395.654 473.244 376.881 479.851 352.218C489.169 317.442 473.668 281.85 444.201 264.274L368.602 220.628ZM177.303 206.34C155.377 215.348 137.756 234.122 131.148 258.783C121.832 293.561 137.331 329.153 166.799 346.727L242.398 390.373C244.68 391.692 247.525 391.684 249.807 390.366L282.357 371.572L183.078 314.253C179.504 312.189 177.303 308.375 177.303 304.251V206.34ZM259.849 279.145V331.858L305.5 358.213L351.15 331.858V279.145L305.5 252.789L259.849 279.145ZM327.276 144.9C308.512 130.418 283.445 124.543 258.782 131.15C224.002 140.471 200.931 171.691 200.445 205.995V293.286C200.445 295.923 201.875 298.381 204.158 299.7L236.707 318.493V203.856C236.707 199.731 238.909 195.916 242.483 193.853L327.276 144.9ZM433.137 177.867C407.675 152.407 369.103 148.038 339.149 164.769L263.55 208.415C261.265 209.734 259.852 212.202 259.852 214.838V252.423L359.132 195.105C362.703 193.041 367.108 193.041 370.682 195.105L455.473 244.06C458.635 220.567 451.189 195.922 433.135 177.867H433.137Z"
          />
        </svg>
      );
    case "antigravity":
      return (
        <svg width={size} height={size} viewBox="0 0 16 16" style={{ color }}>
          <path
            fill="currentColor"
            d="M14.1452 14.6818C14.9937 15.3182 16.2664 14.894 15.0997 13.7273C11.5998 10.3333 12.3421 1 7.99366 1C3.64518 1 4.3876 10.3333 0.887603 13.7273C-0.385123 15 0.993664 15.3182 1.84215 14.6818C5.13002 12.4545 4.9179 8.5303 7.99366 8.5303C11.0694 8.5303 10.8573 12.4545 14.1452 14.6818Z"
          />
        </svg>
      );
    case "cursor":
      return (
        <svg width={size} height={size} viewBox="0 0 24 24" style={{ color }}>
          <path
            fill="currentColor"
            d="M11.503.131 1.891 5.678a.84.84 0 0 0-.42.726v11.188c0 .3.162.575.42.724l9.609 5.55a1 1 0 0 0 .998 0l9.61-5.55a.84.84 0 0 0 .42-.724V6.404a.84.84 0 0 0-.42-.726L12.497.131a1.01 1.01 0 0 0-.996 0M2.657 6.338h18.55c.263 0 .43.287.297.515L12.23 22.918c-.062.107-.229.064-.229-.06V12.335a.59.59 0 0 0-.295-.51l-9.11-5.257c-.109-.063-.064-.23.061-.23"
          />
        </svg>
      );
    case "opencode":
      return (
        <svg width={size} height={size} viewBox="0 0 240 300" style={{ color }}>
          <path
            fill="currentColor"
            fillRule="evenodd"
            d="M240 0H0V300H240ZM180 60H60V240H180Z"
          />
          <path fill="currentColor" opacity="0.45" d="M180 120H60V240H180Z" />
        </svg>
      );
    case "pi":
      return (
        <svg width={size} height={size} viewBox="0 0 16 16" style={{ color }}>
          <path
            fill="currentColor"
            d="M1 1H11.7692V7.9999H8.17942V11.4999H4.58982V15H1V1ZM4.58982 4.50005V7.9999H8.17942V4.50005H4.58982Z"
          />
          <path fill="currentColor" d="M11.7692 7.46154H15V15H11.7692V7.46154Z" />
        </svg>
      );
    case "gemini":
      return (
        <svg width={size} height={size} viewBox="0 0 24 24" style={{ color }}>
          <path
            fill="currentColor"
            d="M11.04 19.32Q12 21.51 12 24q0-2.49.93-4.68.96-2.19 2.58-3.81t3.81-2.55Q21.51 12 24 12q-2.49 0-4.68-.93a12.3 12.3 0 0 1-3.81-2.58 12.3 12.3 0 0 1-2.58-3.81Q12 2.49 12 0q0 2.49-.96 4.68-.93 2.19-2.55 3.81a12.3 12.3 0 0 1-3.81 2.58Q2.49 12 0 12q2.49 0 4.68.96 2.19.93 3.81 2.55t2.55 3.81"
          />
        </svg>
      );
    case "copilot":
      return (
        <svg width={size} height={size} viewBox="0 0 24 24" style={{ color }}>
          <path
            fill="currentColor"
            d="M23.922 16.997C23.061 18.492 18.063 22.02 12 22.02 5.937 22.02.939 18.492.078 16.997A.641.641 0 0 1 0 16.741v-2.869a.883.883 0 0 1 .053-.22c.372-.935 1.347-2.292 2.605-2.656.167-.429.414-1.055.644-1.517a10.098 10.098 0 0 1-.052-1.086c0-1.331.282-2.499 1.132-3.368.397-.406.89-.717 1.474-.952C7.255 2.937 9.248 1.98 11.978 1.98c2.731 0 4.767.957 6.166 2.093.584.235 1.077.546 1.474.952.85.869 1.132 2.037 1.132 3.368 0 .368-.014.733-.052 1.086.23.462.477 1.088.644 1.517 1.258.364 2.233 1.721 2.605 2.656a.841.841 0 0 1 .053.22v2.869a.641.641 0 0 1-.078.256Z"
          />
        </svg>
      );
    case "t3":
      return (
        <svg width={size} height={size} viewBox="7 29 111 74" style={{ color }}>
          <path
            fill="currentColor"
            d="M33.4509 93V47.56H15.5309V37H64.3309V47.56H46.4109V93H33.4509ZM86.7253 93.96C82.832 93.96 78.9653 93.4533 75.1253 92.44C71.2853 91.3733 68.032 89.88 65.3653 87.96L70.4053 78.04C72.5386 79.5867 75.0186 80.8133 77.8453 81.72C80.672 82.6267 83.5253 83.08 86.4053 83.08C89.6586 83.08 92.2186 82.44 94.0853 81.16C95.952 79.88 96.8853 78.12 96.8853 75.88C96.8853 73.7467 96.0586 72.0667 94.4053 70.84C92.752 69.6133 90.0853 69 86.4053 69H80.4853V60.44L96.0853 42.76L97.5253 47.4H68.1653V37H107.365V45.4L91.8453 63.08L85.2853 59.32H89.0453C95.9253 59.32 101.125 60.8667 104.645 63.96C108.165 67.0533 109.925 71.0267 109.925 75.88C109.925 79.0267 109.099 81.9867 107.445 84.76C105.792 87.48 103.259 89.6933 99.8453 91.4C96.432 93.1067 92.0586 93.96 86.7253 93.96Z"
          />
        </svg>
      );
  }
};

export const DeviceIcon: React.FC<{
  kind: "laptop" | "desktop" | "server" | "key" | "lock" | "git";
  size?: number;
  color?: string;
}> = ({ kind, size = 22, color = COLORS.cream }) => {
  switch (kind) {
    case "laptop":
      return (
        <svg width={size} height={size} viewBox="0 0 24 24" style={{ color }}>
          <path
            d="M4.5 16V6.5A1.5 1.5 0 0 1 6 5h12a1.5 1.5 0 0 1 1.5 1.5V16M2.5 16h19l-1 3h-17z"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.8"
            strokeLinejoin="round"
          />
        </svg>
      );
    case "desktop":
      return (
        <svg width={size} height={size} viewBox="0 0 24 24" style={{ color }}>
          <g
            fill="none"
            stroke="currentColor"
            strokeWidth="1.8"
            strokeLinecap="round"
            strokeLinejoin="round"
          >
            <rect x="3" y="4" width="18" height="12" rx="1.5" />
            <path d="M9 20h6M12 16v4" />
          </g>
        </svg>
      );
    case "server":
      return (
        <svg width={size} height={size} viewBox="0 0 24 24" style={{ color }}>
          <g
            fill="none"
            stroke="currentColor"
            strokeWidth="1.8"
            strokeLinecap="round"
            strokeLinejoin="round"
          >
            <rect x="4" y="3.5" width="16" height="7" rx="1.5" />
            <rect x="4" y="13.5" width="16" height="7" rx="1.5" />
            <path d="M8 7h.01M8 17h.01" />
          </g>
        </svg>
      );
    case "key":
      return (
        <svg width={size} height={size} viewBox="0 0 24 24" style={{ color }}>
          <g
            fill="none"
            stroke="currentColor"
            strokeWidth="1.9"
            strokeLinecap="round"
            strokeLinejoin="round"
          >
            <circle cx="8" cy="12" r="4.2" />
            <path d="M12.2 12H21M18 12v3.2M21 12v2.4" />
          </g>
        </svg>
      );
    case "lock":
      return (
        <svg width={size} height={size} viewBox="0 0 24 24" style={{ color }}>
          <g
            fill="none"
            stroke="currentColor"
            strokeWidth="1.9"
            strokeLinecap="round"
            strokeLinejoin="round"
          >
            <rect x="4" y="11" width="16" height="10" rx="2.5" />
            <path d="M8 11V7.5a4 4 0 0 1 8 0V11" />
            <circle cx="12" cy="16" r="1.4" fill="currentColor" />
          </g>
        </svg>
      );
    case "git":
      return (
        <svg width={size} height={size} viewBox="0 0 24 24" style={{ color }}>
          <g
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
            strokeLinecap="round"
            strokeLinejoin="round"
          >
            <circle cx="12" cy="12" r="3.6" />
            <path d="M3 12h5.4M15.6 12H21" />
          </g>
        </svg>
      );
  }
};
