// Package ports declares the interfaces (ports) through which the llm_gateway
// domain talks to the outside world: upstream backends, tokenizers, clocks and
// telemetry sinks. Adapters implement these; the domain depends only on them.
package ports
