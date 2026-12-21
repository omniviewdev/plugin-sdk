---
name: inspect_resource
title: Inspect a resource
description: Use when the person asks why a resource is in an unexpected state.
applies_to: ["example:/widgets"]
signals: [failed, pending]
uses:
  list: {op: list, type: "example:/widgets"}
---
Find the cause before you suggest a change.

1. List the resources with [[list]] and find the one the person means.
2. Read its status and its recent events.
3. Read the notes reference for causes that are known.
4. Say what you found and how you know it. Offer a change only after that.
