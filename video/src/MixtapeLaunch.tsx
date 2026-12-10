import React from "react";
import { Audio, Sequence, staticFile, useCurrentFrame } from "remotion";
import { CaptionBar, FontsLoader, StudioBackdrop } from "./components/StudioChrome";
import {
  SceneBelief,
  SceneCTA,
  SceneEndCard,
} from "./scenes/ClosingScenes";
import { SceneHook, SceneMentalModel } from "./scenes/OpeningScenes";
import {
  SceneEditSync,
  SceneManagePrune,
  SceneSecrets,
  SceneSwitchSeconds,
} from "./scenes/WalkthroughScenes";
import { SCENES, SCENE_LIST } from "./timing";

const ACT_LABELS: Record<string, string> = {
  hook: "DECK · INTRO",
  mental_model: "TRACK · HUB",
  edit_sync: "STEP 01 · WORK ANYWHERE",
  manage_prune: "STEP 02 · PRUNE",
  secrets: "STEP 03 · KEYSTORE",
  switch_seconds: "STEP 04 · FAST-SYNC",
  belief: "RECORD ONCE",
  cta: "MIXTAPEAI.DEV",
  end_card: "STOP",
};

export const MixtapeLaunch: React.FC = () => {
  const frame = useCurrentFrame();

  const currentScene =
    SCENE_LIST.find(
      (s) => frame >= s.startFrame && frame < s.startFrame + s.durationInFrames
    ) ?? SCENE_LIST[SCENE_LIST.length - 1];

  const showHud =
    currentScene.id !== "hook" && currentScene.id !== "end_card";
  const actLabel = ACT_LABELS[currentScene.id] ?? "PLAY";

  return (
    <>
      <FontsLoader />
      <Audio src={staticFile("audio/master.wav")} />

      <StudioBackdrop showHud={showHud} actLabel={actLabel}>
        <Sequence
          from={SCENES.hook.startFrame}
          durationInFrames={SCENES.hook.durationInFrames}
        >
          <SceneHook durationInFrames={SCENES.hook.durationInFrames} />
        </Sequence>

        <Sequence
          from={SCENES.mental_model.startFrame}
          durationInFrames={SCENES.mental_model.durationInFrames}
        >
          <SceneMentalModel durationInFrames={SCENES.mental_model.durationInFrames} />
        </Sequence>

        <Sequence
          from={SCENES.edit_sync.startFrame}
          durationInFrames={SCENES.edit_sync.durationInFrames}
        >
          <SceneEditSync durationInFrames={SCENES.edit_sync.durationInFrames} />
        </Sequence>

        <Sequence
          from={SCENES.manage_prune.startFrame}
          durationInFrames={SCENES.manage_prune.durationInFrames}
        >
          <SceneManagePrune durationInFrames={SCENES.manage_prune.durationInFrames} />
        </Sequence>

        <Sequence
          from={SCENES.secrets.startFrame}
          durationInFrames={SCENES.secrets.durationInFrames}
        >
          <SceneSecrets durationInFrames={SCENES.secrets.durationInFrames} />
        </Sequence>

        <Sequence
          from={SCENES.switch_seconds.startFrame}
          durationInFrames={SCENES.switch_seconds.durationInFrames}
        >
          <SceneSwitchSeconds durationInFrames={SCENES.switch_seconds.durationInFrames} />
        </Sequence>

        <Sequence
          from={SCENES.belief.startFrame}
          durationInFrames={SCENES.belief.durationInFrames}
        >
          <SceneBelief durationInFrames={SCENES.belief.durationInFrames} />
        </Sequence>

        <Sequence
          from={SCENES.cta.startFrame}
          durationInFrames={SCENES.cta.durationInFrames}
        >
          <SceneCTA durationInFrames={SCENES.cta.durationInFrames} />
        </Sequence>

        <Sequence
          from={SCENES.end_card.startFrame}
          durationInFrames={SCENES.end_card.durationInFrames}
        >
          <SceneEndCard durationInFrames={SCENES.end_card.durationInFrames} />
        </Sequence>

        <CaptionBar />
      </StudioBackdrop>
    </>
  );
};
