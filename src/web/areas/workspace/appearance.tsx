import { useId, type CSSProperties } from "react";
import {
  LETTER_SPACING,
  TEXT_WIDTH,
  type TextSetting,
} from "../../../shared/font";
import { Button, Panel, Segmented, useMedia } from "../../kit";
import {
  fontOptions,
  useFont,
  useTextSetting,
  type FontPreference,
} from "../../shell/font";
import { usePreviewsSetting } from "../../shell/page-preview-setting";
import { SingleKeysSwitch } from "../../shell/single-keys";
import {
  themeOptions,
  useTheme,
  type ThemePreference,
} from "../../shell/theme";
import { ChoiceCard } from "./choice-card";

// Settings › Appearance: how Foundry looks in this browser, for whoever uses
// it, in every role and in a local build. Nothing here reaches the WFE: each
// choice is kept in localStorage and shows at once, in every tab. The theme
// is the account menu's and the command palette's (shell/theme.ts), the font
// the palette's too (shell/font.ts).

const FONT_COPY: Record<FontPreference, string> = {
  "helix-mono": "Helix’s monospace, for all of Foundry’s text.",
  geist: "A sans-serif for text, with Geist Mono for code and figures.",
};

const MINUS = "\u2212";
// What each slider's value reads as, beside it and to a screen reader.
const widthText = (v: number) => `${v}%`;
const spacingText = (v: number) =>
  v === 0 ? "0em" : `${v < 0 ? MINUS : "+"}${Math.abs(v) / 100}em`;

function TextSlider({
  setting,
  label,
  text,
}: {
  setting: TextSetting;
  label: string;
  text: (value: number) => string;
}) {
  const [value, setValue] = useTextSetting(setting),
    id = useId();
  return (
    <>
      <label htmlFor={id}>{label}</label>
      <input
        id={id}
        type="range"
        min={setting.min}
        max={setting.max}
        step={setting.step}
        value={value}
        // How far along the track the value sits, for its filled part.
        style={
          {
            "--wk-fill": `${((value - setting.min) / (setting.max - setting.min)) * 100}%`,
          } as CSSProperties
        }
        aria-valuetext={text(value)}
        onChange={(e) => setValue(Number(e.target.value))}
      />
      <output htmlFor={id}>{text(value)}</output>
    </>
  );
}

// Helix Mono's letter spacing and letter width, as the whole app shows
// them at once. A reset puts both back to Foundry's defaults.
function HelixMonoSliders() {
  const [width, setWidth] = useTextSetting(TEXT_WIDTH),
    [spacing, setSpacing] = useTextSetting(LETTER_SPACING),
    changed =
      width !== TEXT_WIDTH.initial || spacing !== LETTER_SPACING.initial;
  return (
    <>
      <div className="wk-sliders">
        <TextSlider
          setting={LETTER_SPACING}
          label="Letter spacing"
          text={spacingText}
        />
        <TextSlider setting={TEXT_WIDTH} label="Text width" text={widthText} />
      </div>
      <div className="wk-sliders-foot">
        <p className="wk-note">Text width 100% is Helix Mono as released.</p>
        <Button
          variant="ghost"
          size="sm"
          disabled={!changed}
          onClick={() => {
            setWidth(TEXT_WIDTH.initial);
            setSpacing(LETTER_SPACING.initial);
          }}
        >
          Reset
        </Button>
      </div>
    </>
  );
}

export function AppearanceTab() {
  const [font, setFont] = useFont(),
    [theme, setTheme] = useTheme(),
    [previews, setPreviews] = usePreviewsSetting(),
    // Previews open only where a pointer rests on the sidebar.
    hovers = useMedia("(hover: hover) and (pointer: fine)");
  return (
    <>
      <Panel
        title="Font"
        subtitle="How Foundry sets its text in this browser."
        padded={false}
      >
        <div className="wk-pad wk-appearance">
          <fieldset className="plain-fieldset">
            <legend className="hf-sr-only">Font</legend>
            <div className="choice-options provider-options">
              {fontOptions.map((o) => (
                // Each card is set in the face it offers.
                <ChoiceCard
                  key={o.value}
                  name="font"
                  title={o.label}
                  description={FONT_COPY[o.value]}
                  icon={<span className="wk-font-sample">Aa</span>}
                  className={`wk-font-card wk-font-card--${o.value}`}
                  checked={font === o.value}
                  onChange={() => setFont(o.value)}
                />
              ))}
            </div>
          </fieldset>
          {font === "helix-mono" && <HelixMonoSliders />}
        </div>
      </Panel>
      <Panel
        title="Theme"
        subtitle="System follows your device’s setting. The account menu changes it too."
        padded={false}
      >
        <div className="wk-pad">
          <Segmented
            label="Theme"
            value={theme}
            onChange={(v) => setTheme(v as ThemePreference)}
            options={themeOptions}
          />
        </div>
      </Panel>
      <Panel title="Sidebar" padded={false}>
        <div className="wk-pad">
          <label className="checkbox">
            <input
              type="checkbox"
              role="switch"
              checked={previews}
              onChange={(e) => setPreviews(e.target.checked)}
            />
            Show page previews when resting on the sidebar
          </label>
          <p className="wk-note">
            {hovers
              ? "Resting the pointer on a section shows its page in miniature beside it. Off, the sidebar’s icons show their names instead."
              : "This device has no pointer that rests on the sidebar, so it shows no previews."}
          </p>
        </div>
      </Panel>
      <Panel title="Keyboard" padded={false}>
        <div className="wk-pad">
          <SingleKeysSwitch />
        </div>
      </Panel>
    </>
  );
}
