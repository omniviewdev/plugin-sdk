---
name: explain_resource
title: Explain a widget
description: Use when the person asks what a widget is for and how it is set up.
arguments:
  - name: connection
    description: The connection that holds the widget.
    kind: connection
    required: true
  - name: widget
    description: The widget to explain.
    kind: resource
    types: ["widgets:/widgets"]
    required: true
---
Explain the widget {{widget}} on {{connection}}.

## Steps

1. Read the size of {{widget}}.
2. Say what it holds and why.
