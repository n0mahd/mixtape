import React from "react";
import { COLORS, FONTS, STRIPES } from "../theme";

export interface Pt {
  x: number;
  y: number;
}

export interface SampledPath {
  d: string;
  pts: Pt[];
  cum: number[];
  totalLen: number;
}

/** Sample a cubic bezier curve into a uniform arc-length lookup table. */
export function sampleCubic(
  p0: Pt,
  c1: Pt,
  c2: Pt,
  p3: Pt,
  steps = 72
): SampledPath {
  const pts: Pt[] = [];
  const cum: number[] = [0];
  let total = 0;
  for (let i = 0; i <= steps; i++) {
    const t = i / steps;
    const m = 1 - t;
    const x =
      m * m * m * p0.x +
      3 * m * m * t * c1.x +
      3 * m * t * t * c2.x +
      t * t * t * p3.x;
    const y =
      m * m * m * p0.y +
      3 * m * m * t * c1.y +
      3 * m * t * t * c2.y +
      t * t * t * p3.y;
    pts.push({ x, y });
    if (i > 0) {
      total += Math.hypot(x - pts[i - 1].x, y - pts[i - 1].y);
      cum.push(total);
    }
  }
  const d = `M ${p0.x.toFixed(1)} ${p0.y.toFixed(1)} C ${c1.x.toFixed(1)} ${c1.y.toFixed(1)}, ${c2.x.toFixed(1)} ${c2.y.toFixed(1)}, ${p3.x.toFixed(1)} ${p3.y.toFixed(1)}`;
  return { d, pts, cum, totalLen: total };
}

/** Build a polyline SampledPath from arbitrary ordered points (e.g. lines + arcs). */
export function samplePolyline(pts: Pt[]): SampledPath {
  const cum: number[] = [0];
  let total = 0;
  for (let i = 1; i < pts.length; i++) {
    total += Math.hypot(pts[i].x - pts[i - 1].x, pts[i].y - pts[i - 1].y);
    cum.push(total);
  }
  const d = pts
    .map((p, i) => `${i === 0 ? "M" : "L"} ${p.x.toFixed(1)} ${p.y.toFixed(1)}`)
    .join(" ");
  return { d, pts, cum, totalLen: total };
}

export function pointAtDist(path: SampledPath, dist: number): Pt {
  const { pts, cum, totalLen } = path;
  if (dist <= 0) return pts[0];
  if (dist >= totalLen) return pts[pts.length - 1];
  let lo = 0;
  let hi = cum.length - 1;
  while (lo + 1 < hi) {
    const mid = (lo + hi) >> 1;
    if (cum[mid] <= dist) lo = mid;
    else hi = mid;
  }
  const seg = cum[hi] - cum[lo];
  const f = seg > 1e-6 ? (dist - cum[lo]) / seg : 0;
  return {
    x: pts[lo].x + (pts[hi].x - pts[lo].x) * f,
    y: pts[lo].y + (pts[hi].y - pts[lo].y) * f,
  };
}

function subPathD(path: SampledPath, dStart: number, dEnd: number, step = 8): string {
  const s0 = Math.max(0, dStart);
  const s1 = Math.min(path.totalLen, dEnd);
  if (s1 <= s0 + 0.5) return "";
  const count = Math.max(2, Math.ceil((s1 - s0) / step));
  let d = "";
  for (let i = 0; i <= count; i++) {
    const p = pointAtDist(path, s0 + ((s1 - s0) * i) / count);
    d += `${i === 0 ? "M" : "L"}${p.x.toFixed(1)} ${p.y.toFixed(1)}`;
  }
  return d;
}

/**
 * Exact 5-layer luminous specular tape strand from mixtapeai.dev:
 * halo + calm base + glow + vivid colour + cream specular core shine + racing comets + glowing record head.
 */
export const LuminousRibbon: React.FC<{
  path: SampledPath;
  color: string;
  strokeWidth?: number;
  progress?: number; // 0..1 drawn fraction
  frame: number;
  cometCount?: number;
  cometSpeed?: number;
  cometPhase?: number;
  showBase?: boolean;
  showHead?: boolean;
}> = ({
  path,
  color,
  strokeWidth = 6,
  progress = 1,
  frame,
  cometCount = 2,
  cometSpeed = 7.5,
  cometPhase = 0,
  showBase = true,
  showHead = true,
}) => {
  const p = Math.max(0, Math.min(1, progress));
  const drawn = p * path.totalLen;
  const dashArray = `${drawn.toFixed(1)} ${(path.totalLen + 40).toFixed(1)}`;
  const tailLen = strokeWidth * 16;

  const headPt = showHead && p > 0.01 && p < 0.992 ? pointAtDist(path, drawn) : null;
  const headPulse = 1 + Math.sin(frame * 0.22 + cometPhase) * 0.16;

  const comets: { d1: string; d2: string; head: Pt }[] = [];
  if (drawn > 24 && cometCount > 0) {
    for (let c = 0; c < cometCount; c++) {
      const s =
        (((c * path.totalLen) / cometCount + cometPhase * 90 + frame * cometSpeed) %
          path.totalLen +
          path.totalLen) %
        path.totalLen;
      if (s < drawn - 6) {
        const d1 = subPathD(path, s - tailLen, s, 7);
        const d2 = subPathD(path, s - tailLen * 0.45, s, 7);
        comets.push({ d1, d2, head: pointAtDist(path, s) });
      }
    }
  }

  return (
    <g fill="none" strokeLinecap="round" strokeLinejoin="round">
      {/* Calm atmospheric halo + baseline ahead of the record head */}
      {showBase && (
        <>
          <path
            d={path.d}
            stroke={color}
            strokeOpacity={0.11}
            strokeWidth={strokeWidth * 3.4}
          />
          <path
            d={path.d}
            stroke={color}
            strokeOpacity={0.34}
            strokeWidth={strokeWidth}
          />
        </>
      )}

      {/* Active luminous ribbon + cream specular core shine */}
      {drawn > 0.5 && (
        <>
          <path
            d={path.d}
            stroke={color}
            strokeOpacity={0.26}
            strokeWidth={strokeWidth * 2.6}
            strokeDasharray={dashArray}
          />
          <path
            d={path.d}
            stroke={color}
            strokeOpacity={1}
            strokeWidth={strokeWidth}
            strokeDasharray={dashArray}
          />
          {/* The signature website specular shine down the middle */}
          <path
            d={path.d}
            stroke={COLORS.cream}
            strokeOpacity={0.58}
            strokeWidth={Math.max(1.3, strokeWidth * 0.27)}
            strokeDasharray={dashArray}
          />
        </>
      )}

      {/* Racing glowing comets */}
      {comets.map((cm, idx) => (
        <g key={idx}>
          {cm.d1 && (
            <path
              d={cm.d1}
              stroke={color}
              strokeWidth={strokeWidth * 1.15}
              strokeOpacity={0.58}
            />
          )}
          {cm.d2 && (
            <path
              d={cm.d2}
              stroke={COLORS.cream}
              strokeWidth={Math.max(1.5, strokeWidth * 0.45)}
              strokeOpacity={0.9}
            />
          )}
          <circle
            cx={cm.head.x}
            cy={cm.head.y}
            r={strokeWidth * 2.0}
            fill={color}
            fillOpacity={0.38}
          />
          <circle
            cx={cm.head.x}
            cy={cm.head.y}
            r={strokeWidth * 0.68}
            fill={COLORS.cream}
          />
        </g>
      ))}

      {/* Leading glowing record head while drawing */}
      {headPt && (
        <g
          transform={`translate(${headPt.x.toFixed(1)} ${headPt.y.toFixed(1)}) scale(${headPulse.toFixed(2)})`}
        >
          <circle r={strokeWidth * 1.8} fill={color} fillOpacity={0.28} />
          <circle r={strokeWidth * 0.92} fill={color} fillOpacity={0.62} />
          <circle r={strokeWidth * 0.45} fill={COLORS.cream} />
        </g>
      )}
    </g>
  );
};

/**
 * Exact Act 2 twisting five-colour sine-wave braid from mixtapeai.dev
 * with optional outbound & return cream packets.
 */
export const TwistingBraid: React.FC<{
  x0: number;
  y0: number;
  x1: number;
  y1: number;
  frame: number;
  branchIndex: number;
  amp?: number;
  burst?: number;
  opacity?: number;
  outT?: number; // -1 hidden, 0..1 riding downward
  outLabel?: string;
  backT?: number; // -1 hidden, 0..1 riding upward
}> = ({
  x0,
  y0,
  x1,
  y1,
  frame,
  branchIndex,
  amp = 6,
  burst = 0,
  opacity = 1,
  outT = -1,
  outLabel,
  backT = -1,
}) => {
  const h = y1 - y0;
  const center = sampleCubic(
    { x: x0, y: y0 },
    { x: x0, y: y0 + h * 0.55 },
    { x: x1, y: y1 - h * 0.55 },
    { x: x1, y: y1 },
    44
  );

  const tw = frame * (0.055 + burst * 0.14);
  const N = 44;
  const strandPaths: string[] = ["", "", "", "", ""];

  for (let j = 0; j <= N; j++) {
    const f = j / N;
    const s = center.totalLen * f;
    const q0 = pointAtDist(center, Math.max(0, s - 2));
    const q1 = pointAtDist(center, Math.min(center.totalLen, s + 2));
    const tx = q1.x - q0.x;
    const ty = q1.y - q0.y;
    const tl = Math.hypot(tx, ty) || 1;
    const nx = -ty / tl;
    const ny = tx / tl;
    const c = pointAtDist(center, s);
    const w = Math.pow(Math.sin(Math.PI * f), 0.85);

    for (let k = 0; k < 5; k++) {
      const off =
        (k - 2) * 2.0 * (1 - w) +
        amp * Math.sin(Math.PI * 2 * 1.5 * f + k * 1.2566 + tw + branchIndex * 0.9) * w;
      const px = c.x + nx * off;
      const py = c.y + ny * off;
      strandPaths[k] += `${j === 0 ? "M" : "L"}${px.toFixed(1)} ${py.toFixed(1)}`;
    }
  }

  const outPt = outT >= 0 && outT <= 1 ? pointAtDist(center, outT * center.totalLen) : null;
  const backPt = backT >= 0 && backT <= 1 ? pointAtDist(center, (1 - backT) * center.totalLen) : null;

  return (
    <g opacity={opacity} fill="none" strokeLinecap="round" strokeLinejoin="round">
      <path d={center.d} stroke={COLORS.cream} strokeOpacity={0.06} strokeWidth={18} />
      {strandPaths.map((d, k) => (
        <path
          key={STRIPES[k]}
          d={d}
          stroke={STRIPES[k]}
          strokeOpacity={0.95}
          strokeWidth={2.8}
        />
      ))}

      {/* Outbound signed update packet */}
      {outPt && (
        <g transform={`translate(${outPt.x.toFixed(1)} ${outPt.y.toFixed(1)})`}>
          <circle r={11} fill={COLORS.cream} fillOpacity={0.18} />
          <circle r={4.2} fill={COLORS.cream} />
          {outLabel && (
            <g transform="translate(14 -12)">
              <rect
                width={outLabel.length * 7.6 + 20}
                height={24}
                rx={12}
                fill="#0A0A0C"
                stroke={COLORS.cream}
                strokeOpacity={0.58}
                strokeWidth={1.2}
              />
              <text
                x={10}
                y={16}
                fill={COLORS.cream}
                style={{ fontFamily: FONTS.mono, fontSize: 12 }}
              >
                {outLabel}
              </text>
            </g>
          )}
        </g>
      )}

      {/* Return memory/status packet */}
      {backPt && (
        <g transform={`translate(${backPt.x.toFixed(1)} ${backPt.y.toFixed(1)})`}>
          <circle r={8} fill={COLORS.amber} fillOpacity={0.22} />
          <circle r={3.2} fill={COLORS.cream} />
        </g>
      )}
    </g>
  );
};

/**
 * Exact Hub Core Reel from the bottom of mixtapeai.dev:
 * Five continuous luminous cream-shined tapes enter tangentially and wind solidly round
 * the rotating cream sprocket hub, surrounded by the outer dashed ring, 12 rotating
 * triangular direction ticks, and the curved `commit · sign · sync` arc.
 */
export const WebsiteHubCoreReel: React.FC<{
  size?: number;
  frame: number;
  stage?: 0 | 1 | 2;
  drawProgress?: number;
}> = ({ size = 410, frame, stage = 0, drawProgress = 1 }) => {
  const arcId = React.useId();

  // Exact website geometry in local reel coordinates (-150..150)
  const sw = 5.0;
  const p = 8.2;
  const Rm = 46 + sw / 2 + 2 * p; // ~64.9
  const R0 = Rm - 2 * p; // ~48.5 (inner cyan track radius)

  // Build each of the 5 winding ribbons: vertical/curved approach on left -> counter-clockwise wrap around hub
  const windingPaths = React.useMemo(() => {
    return STRIPES.map((_, i) => {
      const post = (2 - i) * p; // i=0 red outermost (+2p), i=4 cyan innermost (-2p)
      const R = Rm + post;
      const colX = -130 + i * 16; // incoming channels above-left converging onto tangent lx2 = -R
      const yA = -168;
      const yB = -(Rm + 2 * p) - 22;
      const lx2 = -R;
      const k2 = (yB - yA) * 0.55;

      const pts: Pt[] = [];
      // 1. S-curve approach into tangent point (-R, yB)
      for (let s = 0; s <= 24; s++) {
        const t = s / 24;
        const m = 1 - t;
        const x =
          m * m * m * colX +
          3 * m * m * t * colX +
          3 * m * t * t * lx2 +
          t * t * t * lx2;
        const y =
          m * m * m * yA +
          3 * m * m * t * (yA + k2) +
          3 * m * t * t * (yB - k2) +
          t * t * t * yB;
        pts.push({ x, y });
      }
      // 2. Straight tangent down to (-R, 0)
      pts.push({ x: lx2, y: 0 });
      // 3. Exact website counter-clockwise wrap around (0, 0)
      // site/public/index.html line 936: P.arc(cx, cy, R, Math.PI, i === 4 ? -Math.PI : -(Math.PI - Math.acos(R0 / R)) + 0.2)
      const a0 = Math.PI;
      const a1 = i === 4 ? -Math.PI : -(Math.PI - Math.acos(Math.min(1, R0 / R))) + 0.2;
      const arcSteps = 72;
      for (let k = 1; k <= arcSteps; k++) {
        const a = a0 + ((a1 - a0) * k) / arcSteps;
        pts.push({ x: R * Math.cos(a), y: R * Math.sin(a) });
      }
      return samplePolyline(pts);
    });
  }, []);

  const hubAngle = -(frame * 2.15);
  const ticksAngle = (frame * 0.65) % 360;

  return (
    <svg
      width={size}
      height={size}
      viewBox="-145 -145 290 290"
      style={{ overflow: "visible" }}
    >
      <defs>
        <path id={arcId} d="M-95 0A95 95 0 0 0 95 0" />
        {/* Soft luminance fade mask at top of incoming ribbon tails */}
        <linearGradient id={`${arcId}-fade`} x1="0" y1="-172" x2="0" y2="-102" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#000000" />
          <stop offset="100%" stopColor="#FFFFFF" />
        </linearGradient>
        <mask id={`${arcId}-mask`} maskUnits="userSpaceOnUse" x="-180" y="-180" width="360" height="360">
          <rect x="-180" y="-102" width="360" height="282" fill="#FFFFFF" />
          <rect x="-180" y="-180" width="360" height="79" fill={`url(#${arcId}-fade)`} />
        </mask>
      </defs>

      {/* The 5 continuous luminous cream-shined ribbons winding around the hub core */}
      <g mask={`url(#${arcId}-mask)`}>
        {windingPaths.map((wp, idx) => (
          <LuminousRibbon
            key={STRIPES[idx]}
            path={wp}
            color={STRIPES[idx]}
            strokeWidth={sw}
            progress={drawProgress}
            frame={frame}
            cometCount={1}
            cometSpeed={5.8}
            cometPhase={idx * 0.72}
            showBase={true}
            showHead={drawProgress < 0.99}
          />
        ))}
      </g>

      {/* Exact outer double ring from site/public/index.html lines 674-675 */}
      <circle r="106" fill="none" stroke="#45424C" strokeWidth="1.2" />
      <circle
        r="106"
        fill="none"
        stroke="#2A282E"
        strokeWidth="1"
        strokeDasharray="2 6"
      />

      {/* Exact 12 rotating triangular direction ticks from site/public/index.html line 1086 */}
      <g transform="scale(-1 1)">
        <g transform={`rotate(${ticksAngle.toFixed(1)})`} fill="#A9A4B1">
          {Array.from({ length: 12 }, (_, q) => (
            <path
              key={q}
              d="M103.3 -2.2L108.7 -2.2L106 2.6Z"
              transform={`rotate(${q * 30 + 15})`}
            />
          ))}
        </g>
      </g>

      {/* Exact curved commit · sign · sync ring text from site/public/index.html line 677 */}
      <text
        textAnchor="middle"
        dy="7"
        style={{
          fontFamily: FONTS.mono,
          fontSize: 10.5,
          letterSpacing: "0.06em",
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

      {/* Exact rotating cream sprocket hub from site/public/index.html lines 678-682 */}
      <g transform={`rotate(${hubAngle.toFixed(1)})`}>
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

      {/* Exact center `mxtp hub` dark pill from site/public/index.html lines 683-684 */}
      <rect
        x="-38"
        y="-9.5"
        width="76"
        height="19"
        rx="4"
        fill="#0A0A0C"
        stroke="#45424C"
        strokeWidth="1"
      />
      <text
        y="3.3"
        textAnchor="middle"
        fill="#FFF4DC"
        style={{ fontFamily: FONTS.mono, fontSize: 9.5 }}
      >
        mxtp hub
      </text>
    </svg>
  );
};
