import React from "react";
import { Composition } from "remotion";
import { MixtapeLaunch } from "./MixtapeLaunch";
import { FPS, TOTAL_FRAMES } from "./timing";

export const RemotionRoot: React.FC = () => {
  return (
    <Composition
      id="MixtapeLaunch"
      component={MixtapeLaunch}
      durationInFrames={TOTAL_FRAMES}
      fps={FPS}
      width={1920}
      height={1080}
    />
  );
};
