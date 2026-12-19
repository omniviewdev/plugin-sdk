// Package telemetrytest is the test kit for code that emits Omniview
// telemetry. It has four parts:
//
//   - Recorder keeps spans, metrics and log records in memory.
//   - Conformance checks (AssertUploadable, AssertMetricsConform,
//     AssertLogsConform) fail a test when output uses a span, metric, event or
//     attribute that the registry does not declare for it.
//   - Canary checks (AssertNoCanary) fail a test when a secret marker the test
//     put into its input shows up anywhere in exported data.
//   - Inventory records span names, attribute keys and parentage, and compares
//     them with a golden file so a change shows up as a diff.
//
// CaptureLogs and AssertDiagnosticsBudget cover the plugin log and the
// diagnostics pull.
//
// Set TELEMETRYTEST_UPDATE=1 to rewrite golden files.
package telemetrytest
