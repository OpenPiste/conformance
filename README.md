# OpenPiste conformance

A test runner that checks the behaviour of OPP2 implementations (scoring apparatus and competition management software) against the specification in [OpenPiste/protocols](https://github.com/OpenPiste/protocols).

The JSON Schemas in the protocols repository check whether a message is well formed. This runner checks whether a device or program behaves as the spec requires: it connects to an MQTT broker, plays one role (software or apparatus), and checks the other side.

Status: not started yet. See [OpenPiste/protocols#41](https://github.com/OpenPiste/protocols/issues/41) for the proposal and the agreed conventions.
