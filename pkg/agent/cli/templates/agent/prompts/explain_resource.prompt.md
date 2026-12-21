---
name: explain_resource
title: Explain a resource
description: Use when the person asks what a resource is for and how it is set up.
arguments:
  - name: connection
    description: The connection that holds the resource.
    kind: connection
    required: true
  - name: resource
    description: The resource to explain.
    kind: resource
    required: true
---
Explain the resource {{resource}} on {{connection}}.

1. Read the resource and its settings.
2. Say what it is for and how it is set up.
3. Point out anything that looks wrong, and say how you know.
