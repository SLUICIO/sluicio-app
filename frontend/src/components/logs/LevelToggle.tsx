// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { LOG_LEVELS, normalizeLevels, type LogLevel } from "../../lib/severity";

// Level filter for the Logs page: All, then one toggle per level. Levels
// are picked independently (Warn and Fatal without Error), so they are
// toggle buttons (aria-pressed) rather than a radio group. All clears the
// pick and is pressed while nothing is picked.
export default function LevelToggle({
  value,
  onChange,
}: {
  value: LogLevel[];
  onChange: (levels: LogLevel[]) => void;
}) {
  const toggle = (name: LogLevel) =>
    onChange(normalizeLevels(value.includes(name) ? value.filter((v) => v !== name) : [...value, name]));
  return (
    <div className="level-seg" role="group" aria-label="Levels">
      <button
        type="button"
        aria-pressed={value.length === 0}
        className="level-seg__btn"
        onClick={() => onChange([])}
      >
        All
      </button>
      {LOG_LEVELS.map((l) => {
        const on = value.includes(l.name);
        const tint = !on ? "" : l.band === "fatal" ? "is-fatal" : l.band === "err" ? "is-err" : l.band === "warn" ? "is-warn" : "";
        return (
          <button
            key={l.name}
            type="button"
            aria-pressed={on}
            className={`level-seg__btn ${tint}`}
            onClick={() => toggle(l.name)}
          >
            {l.label}
          </button>
        );
      })}
    </div>
  );
}
