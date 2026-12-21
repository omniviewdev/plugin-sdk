---
name: crash-loop
title: Find why a widget restarts
description: Use when a widget restarts again and again and the person asks why.
applies_to: ["widgets:/widgets"]
signals: [CrashLoopBackOff, restarts]
uses:
  widgets: {op: list, type: "widgets:/widgets"}
  restart: {action: restart, type: "widgets:/widgets"}
  memory: {metric: memory_bytes, type: "widgets:/widgets"}
  neighbours: {host: omniview/graph.find.v1}
  siblings: {query: widgets-label-selector.v1, type: "widgets:/widgets"}
---
Find why the widget restarts before you suggest a change.

1. List the widgets with [[widgets]] and find the one that restarts.
2. Read its memory with [[memory]]. If it grows until each restart, read the
   memory reference.
3. Find what the widget depends on with [[neighbours]], and the widgets
   beside it with [[siblings]].
4. Offer to restart it with [[restart]]. The person approves it in Omniview.
