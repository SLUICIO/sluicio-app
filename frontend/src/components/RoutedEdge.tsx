// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The lines and labels of a flow as lib/flowRoute placed them.

import { BaseEdge, EdgeText, type Edge, type EdgeProps } from "reactflow";
import { roundedPath, routeKey, type Point, type Route } from "../lib/flowRoute";

function RoutedEdge({ data, sourceX, sourceY, targetX, targetY, style, markerEnd }: EdgeProps<Route>) {
  if (!data) return null;
  // The ends are where React Flow has the two handles.
  const points = [{ x: sourceX, y: sourceY }, ...data.points.slice(1, -1), { x: targetX, y: targetY }];
  return <BaseEdge path={roundedPath(points)} style={style} markerEnd={markerEnd} />;
}

function EdgeLabel({ data, label, labelStyle, labelBgStyle, labelBgPadding }: EdgeProps<Point>) {
  if (!data) return null;
  return <EdgeText x={data.x} y={data.y} label={label} labelStyle={labelStyle} labelBgStyle={labelBgStyle} labelBgPadding={labelBgPadding} labelShowBg />;
}

export const edgeTypes = { routed: RoutedEdge, label: EdgeLabel };

// labelsOnTop takes the labels off the lines and draws them after, each in
// its place. React Flow draws a line with its label, so the next line went
// through it.
export function labelsOnTop(edges: Edge[], places: Map<string, Point>): Edge[] {
  const labels: Edge[] = [];
  const lines = edges.map((e) => {
    const { label, labelStyle, labelBgStyle, labelBgPadding, ...line } = e;
    const at = places.get(routeKey(e));
    if (!label || !at) return e;
    labels.push({
      id: `${e.id}|label`,
      source: e.source,
      target: e.target,
      sourceHandle: e.sourceHandle,
      targetHandle: e.targetHandle,
      type: "label",
      data: at,
      label,
      labelStyle,
      labelBgStyle,
      labelBgPadding,
      focusable: false,
    });
    return line;
  });
  return [...lines, ...labels];
}
