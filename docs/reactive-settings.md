# Reactive settings

A change to a plugin setting reaches the parts of the system that depend on it, and only those. Nothing restarts and nothing reloads.

Three things work together:

1. **Subscriptions** let code react to named settings (`Provider.Subscribe`, `settings.Watch`).
2. **Effects** let a setting declare, in its definition, that changing it drives a subsystem (`Setting.Effects`).
3. **The host** turns a committed change into events for its own subsystems and for the windows.

## Declare an effect

Most plugins need no code. Name the subsystem the setting drives:

```go
sdk.PluginOpts{
    Settings: []settings.Setting{{
        ID:      "kubeconfigs",
        Label:   "Kubeconfigs",
        Type:    settings.Text,
        Default: []string{"~/.kube/config"},
        Effects: []settings.Effect{settings.EffectConnectionDiscovery},
    }},
}
```

| Effect | What happens when the setting changes |
|---|---|
| `settings.EffectConnectionDiscovery` | The host asks the plugin to load its connections again (`Lifecycle.LoadConnections`) and publishes the result. New connections appear. Connections that are no longer discovered are retired like any other discovery change. Other connections keep running. |

`LoadConnections` runs after the new value is in effect in your plugin, so read the setting there as you always do. A setting should not also set `RequiresRestart`: the change applies live.

A host that does not know an effect ignores it. Declaring an effect is safe for every host.

## Subscribe in code

For a reaction the host cannot run for you (reconfigure a watcher, a log level, a pool), subscribe:

```go
cancel := plugin.SettingsProvider.Subscribe(
    settings.Keys("kubeconfigs", "shell"),
    func(ctx context.Context, set settings.ChangeSet) {
        if change, ok := set.Get("kubeconfigs"); ok {
            rearm(ctx, change.Old, change.New)
        }
    },
)
defer cancel()
```

Or watch one setting as a type:

```go
cancel := settings.Watch(plugin.SettingsProvider, "kubeconfigs",
    func(ctx context.Context, c settings.Typed[[]string]) { rearm(ctx, c.Old, c.New) })
```

Delivery rules:

- A handler is told only about the settings its matcher accepts. A change to another setting never calls it.
- A commit that leaves a value as it was tells nobody. The values the host hands the plugin at start are a baseline: they are set and tell nobody.
- One handler call runs at a time, in order. Changes that arrive close together (100 ms window, at most 1 s of postponement) arrive as one `ChangeSet`: `Old` is the value before the first change, `New` the value after the last. A setting that returned to its old value is dropped.
- A change that arrives while the handler runs is delivered after it returns. No change is lost.
- The handler context ends when you cancel the subscription or the plugin shuts down. Stop slow work on it. After `Serve` returns no handler runs.
- A panic in a handler is logged and the subscription keeps working.
- `ChangeSet` holds real values, passwords included. Never log it.

The older `RegisterChangeHandler(category, fn)` keeps working; it has one handler per category, no old values and no key filter.

## Test your plugin

`settingstest.StubProvider` supports `Subscribe`. Call `Publish(ctx, settings.NewChangeSet(...))` to deliver a change and wait until the handlers return.

## Wire

Two optional protobuf fields in `proto/v1/settings/settings.proto`: `Setting.effects` (14) and `SettingsValues.baseline` (3). A plugin built on an earlier SDK declares no effects, and an earlier host ignores them. An earlier host sends no baseline flag, so the plugin tells its subscribers once at start.
