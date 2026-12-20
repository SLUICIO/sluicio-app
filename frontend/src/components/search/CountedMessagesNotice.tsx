// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// An integration whose trace-completion rules name a start step counts only
// the traces with that step as its messages. The list holds the same ones,
// and says so: a poll that found nothing is not a message, and a reader who
// looks for it must see that it was left out and how to get at it.

interface Props {
  startSpans: string[];
  allTraces: boolean;
  onChange: (allTraces: boolean) => void;
}

export default function CountedMessagesNotice({ startSpans, allTraces, onChange }: Props) {
  if (startSpans.length === 0) return null;
  const steps = startSpans.map((s) => `“${s}”`).join(" or ");
  return (
    <div className="flex items-baseline gap-2 border-b border-border px-4 py-2 text-xs text-muted">
      <span>
        {allTraces
          ? `Every trace is listed. The integration counts only those with the step ${steps} as messages.`
          : `Only traces with the step ${steps} are listed, the ones the integration counts as messages.`}
      </span>
      <button type="button" className="underline-offset-2 hover:underline" style={{ color: "var(--primary)" }} onClick={() => onChange(!allTraces)}>
        {allTraces ? "Show only messages" : "Show every trace"}
      </button>
    </div>
  );
}
