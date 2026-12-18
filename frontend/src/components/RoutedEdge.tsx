// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A line of a flow that takes the way lib/flowRoute found around the boxes.

import { BaseEdge, type EdgeProps } from "reactflow";
import { roundedPath, type Route } from "../lib/flowRoute";

export default function RoutedEdge({ data, sourceX, sourceY, targetX, targetY, label, labelStyle, labelBgStyle, labelBgPadding, style, markerEnd }: EdgeProps<Route>) {
  if (!data) return null;
  // The ends are where React Flow has the two handles.
  const points = [{ x: sourceX, y: sourceY }, ...data.points.slice(1, -1), { x: targetX, y: targetY }];
  return (
    <BaseEdge
      path={roundedPath(points)}
      labelX={data.label.x}
      labelY={data.label.y}
      label={label}
      labelStyle={labelStyle}
      labelBgStyle={labelBgStyle}
      labelBgPadding={labelBgPadding}
      style={style}
      markerEnd={markerEnd}
    />
  );
}
