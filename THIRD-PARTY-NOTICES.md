# Third-Party Notices

go-fabric is licensed under the Apache License 2.0 (see [`LICENSE`](./LICENSE)
and [`NOTICE`](./NOTICE); `v0.4.0` and earlier were MIT). On the Matter side it
follows `matter.js` as its reference implementation, and it depends on a
small set of Go modules. Of matter.js's files the tree holds eleven test
fixtures, in `thread/otbr/otbrtest/fixtures.go`, and no other. The parts
derived from matter.js, from connectedhomeip, from matterjs-server, from
zigbee-herdsman-converters, from cie-rgb-converter and from grandcat/zeroconf are
listed under their headings below; the Go files
that mirror or port one of them cite the upstream file and function in a
file-top or inline comment, so the provenance stays auditable.

This file records the upstream projects, their licenses, and the verbatim
copyright notices they carry, so that the people behind them are credited and
the license obligations travel with any redistribution.

Full license texts referenced below live under [`licenses/`](./licenses/):
[`MIT.txt`](./licenses/MIT.txt), [`Apache-2.0.txt`](./licenses/Apache-2.0.txt),
[`LICENSE-filippo.io-nistec.txt`](./licenses/LICENSE-filippo.io-nistec.txt),
[`LICENSE-openthread.txt`](./licenses/LICENSE-openthread.txt),
[`LICENSE-cie-rgb-converter.txt`](./licenses/LICENSE-cie-rgb-converter.txt),
[`LICENSE-grandcat-zeroconf.txt`](./licenses/LICENSE-grandcat-zeroconf.txt)
and [`LICENSE-zigbee-herdsman-converters.txt`](./licenses/LICENSE-zigbee-herdsman-converters.txt),
alongside the reproduced upstream
[`NOTICE-matter.js.txt`](./licenses/NOTICE-matter.js.txt) and
[`NOTICE-connectedhomeip.txt`](./licenses/NOTICE-connectedhomeip.txt).

---

## The Matter-side gold standard

### matter.js — Apache-2.0

matter.js is the reference implementation this module follows
([`docs/why-go-fabric.md`](./docs/why-go-fabric.md)). Derived from it:

- **Extracted:** the Matter data model (cluster and device-type definitions,
  ids, revisions, conformance, constraints, defaults, access), embedded as
  `parity/schema.json`; `schema/`, `cluster/spec/` and `device/` are
  generated from it, for Matter 1.7 with what connectedhomeip states of it
  (below).
- **Mirrored:** behaviour, defaults, status codes and wire shape; the Go
  files cite the matter.js `path:function` they mirror.
- **Ported:** matter.js's tests, by meaning, in the `*parity_matterjs_test.go`
  files; and several packages that are ports of named matter.js files,
  function by function, with matter.js's comment sentences carried over where
  they explain the same step. Each such package names its matter.js source in
  its package doc or file comments.
- **Test keys and certificates:** `secure/attestation/testpaa.go` holds the
  two test PAAs of
  `packages/protocol/src/certificate/ChipPAAuthorities.ts`, which takes them
  from connectedhomeip (see its test vectors below). They reach every build
  that imports `secure/attestation`.

- Source: <https://github.com/matter-js/matter.js>
- Copyright: Copyright 2022-2026 Matter.js Authors (`LICENSE:189`). Three of the
  source files carry "Copyright 2022-2023 Project CHIP Authors" in their
  header: `packages/protocol/src/session/GroupSession.ts` (parts of it in
  `groups/` and `secure/channel/group.go`),
  `packages/protocol/src/interaction/FabricAccessControl.ts` (parts of it in
  `internal/aclrule/`) and
  `packages/protocol/test/groups/FabricGroupsManagerTest.ts` (in
  `groups/fabric_groups_manager_parity_matterjs_test.go`).
  The project began under the Connectivity Standards Alliance organisation
  (`project-chip`, which still redirects) and now lives in its own
  `matter-js` organisation, self-described as an unofficial implementation
  of the Matter protocol. It is not a CSA project and is not certified.
- License: Apache License 2.0 — see [`licenses/Apache-2.0.txt`](./licenses/Apache-2.0.txt).
- Upstream `NOTICE`, reproduced verbatim as required by its own final line:
  [`licenses/NOTICE-matter.js.txt`](./licenses/NOTICE-matter.js.txt).
- No other file of matter.js is reproduced than the eleven test fixtures
  named below this list. What does ship inside every binary
  built from this module is the parity schema snapshot — the matter.js
  element model extracted at the pinned commit — embedded from
  `parity/schema.json` (3,893,995 bytes) by the `//go:embed` in
  `parity/parity.go`.

`thread/otbr/otbrtest/fixtures.go` holds the eleven recorded border router
responses of matter.js
`packages/thread-br-client/test/fixtures/otbr-rest/` at commit `862ad75f`
(Apache-2.0); the file names its source. They are test data in a public
package and reach a build that imports `thread/otbr/otbrtest`.

### connectedhomeip — Apache-2.0

connectedhomeip is the CSA's reference implementation. It decides where
matter.js leaves a behaviour open. Derived from it:

- **Ported:** the joint commissioning code — `client/jcm`
  (`src/credentials/jcm`) and `controller/commissioner/jcm.go`
  (`src/controller/jcm`), "Copyright (c) 2025 Project CHIP Authors". Both
  reach a build that imports them.
- **Ported:** whole servers transcribed rule by rule, or parts of a file, which
  names them:

<!-- files with portions of connectedhomeip: written by `make headers` -->

| File | Source | Copyright |
| --- | --- | --- |
| `ble/bluez/central_linux.go` | `src/platform/Linux/bluez/ChipDeviceScanner.cpp` | 2021-2022 Project CHIP Authors |
| `ble/bluez/peripheral_linux.go` | `src/platform/Linux/BLEManagerImpl.cpp` | 2020-2026 Project CHIP Authors; 2018 Nest Labs, Inc |
|  | `src/platform/Linux/bluez/BluezAdvertisement.cpp` | 2020-2023 Project CHIP Authors |
|  | `src/platform/Linux/bluez/BluezConnection.cpp` | 2020 Project CHIP Authors |
|  | `src/platform/Linux/bluez/BluezEndpoint.cpp` | 2020-2022 Project CHIP Authors; 2016-2019 The OpenThread Authors (BSD-3-Clause) |
| `bridge/receive.go` | `src/transport/SessionManager.cpp` | 2020-2021 Project CHIP Authors; 2013-2017 Nest Labs, Inc |
| `bridge/receive_dispatch.go` | `src/app/InteractionModelEngine.cpp` | 2020-2021 Project CHIP Authors |
| `client/jcm/doc.go` | `src/credentials/jcm/TrustVerification.cpp` | 2025 Project CHIP Authors |
|  | `src/credentials/jcm/TrustVerification.h` | 2025 Project CHIP Authors |
|  | `src/credentials/jcm/VendorIdVerificationClient.cpp` | 2025 Project CHIP Authors |
|  | `src/credentials/jcm/VendorIdVerificationClient.h` | 2025 Project CHIP Authors |
| `client/jcm/trust.go` | `src/credentials/jcm/TrustVerification.cpp` | 2025 Project CHIP Authors |
|  | `src/credentials/jcm/TrustVerification.h` | 2025 Project CHIP Authors |
| `client/jcm/vendorid.go` | `src/credentials/jcm/VendorIdVerificationClient.cpp` | 2025 Project CHIP Authors |
|  | `src/credentials/jcm/VendorIdVerificationClient.h` | 2025 Project CHIP Authors |
| `cluster/alarm/smokecoalarm_server.go` | `examples/smoke-co-alarm-app/silabs/src/SmokeCoAlarmManager.cpp` | 2023 Project CHIP Authors |
| `cluster/alarm/test_event_triggers.go` | `src/app/clusters/smoke-co-alarm-server/SmokeCOTestEventTriggerHandler.h` | 2023 Project CHIP Authors |
| `cluster/alarmbase/alarmbase.go` | `src/app/clusters/alarm-base-server/AlarmBaseCluster.cpp` | 2026 Project CHIP Authors |
|  | `src/app/clusters/alarm-base-server/Delegate.h` | 2026 Project CHIP Authors |
| `cluster/appliance/microwave.go` | `src/app/clusters/microwave-oven-control-server/MicrowaveOvenControlCluster.cpp` | 2023-2026 Project CHIP Authors |
| `cluster/boolcfg/boolcfg.go` | `src/app/clusters/boolean-state-configuration-server/BooleanStateConfigurationCluster.cpp` | 2023-2025 Project CHIP Authors |
|  | `src/app/clusters/boolean-state-configuration-server/BooleanStateConfigurationCluster.h` | 2025 Project CHIP Authors |
| `cluster/camera/avsettings.go` | `src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementConstants.h` | 2025 Project CHIP Authors |
|  | `src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementLogic.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementLogic.h` | 2025 Project CHIP Authors |
| `cluster/camera/avstream.go` | `examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/camera-av-stream-management-server/CameraAVStreamManagementCluster.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/camera-av-stream-management-server/CameraAVStreamManagementCluster.h` | 2025 Project CHIP Authors |
| `cluster/camera/chime.go` | `src/app/clusters/chime-server/ChimeCluster.cpp` | 2024-2025 Project CHIP Authors |
| `cluster/camera/provider.go` | `examples/camera-app/linux/src/clusters/webrtc-provider/webrtc-provider-manager.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/webrtc-transport-provider-server/WebRTCTransportProviderCluster.cpp` | 2025 Project CHIP Authors |
| `cluster/camera/pushtransport.go` | `examples/camera-app/linux/src/clusters/push-av-stream-transport/push-av-stream-manager.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/push-av-stream-transport-server/PushAVStreamTransportLogic.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/push-av-stream-transport-server/constants.h` | 2021-2025 Project CHIP Authors |
|  | `src/app/clusters/push-av-stream-transport-server/push-av-stream-transport-storage.h` | 2025 Project CHIP Authors |
| `cluster/camera/pushurl.go` | `src/app/clusters/push-av-stream-transport-server/PushAVStreamTransportLogic.cpp` | 2025 Project CHIP Authors |
| `cluster/camera/zone.go` | `src/app/clusters/zone-management-server/ZoneManagementCluster.cpp` | 2025-2026 Project CHIP Authors |
| `cluster/closure/closurecontrol_server.go` | `src/app/clusters/closure-control-server/ClosureControlCluster.cpp` | 2025-2026 Project CHIP Authors |
| `cluster/closure/closuredimension_server.go` | `src/app/clusters/closure-dimension-server/ClosureDimensionCluster.cpp` | 2024 Project CHIP Authors |
| `cluster/core/commissioner_control.go` | `examples/fabric-sync/bridge/CommissionerControlDelegate.cpp` | 2024-2026 Project CHIP Authors |
|  | `examples/fabric-sync/bridge/CommissionerControlDelegate.h` | 2024-2026 Project CHIP Authors |
|  | `src/app/clusters/commissioner-control-server/CommissionerControlCluster.cpp` | 2024-2026 Project CHIP Authors |
|  | `src/app/clusters/commissioner-control-server/Delegate.h` | 2024 Project CHIP Authors |
| `cluster/core/diagnostic_logs.go` | `src/app/clusters/diagnostic-logs-server/BDXDiagnosticLogsProvider.cpp` | 2023 Project CHIP Authors |
|  | `src/app/clusters/diagnostic-logs-server/DiagnosticLogsCluster.cpp` | 2025 Project CHIP Authors |
| `cluster/core/ecosystem_information.go` | `src/app/clusters/ecosystem-information-server/ecosystem-information-server.cpp` | 2024 Project CHIP Authors |
| `cluster/core/general_commissioning_tc.go` | `src/app/clusters/general-commissioning-server/GeneralCommissioningCluster.cpp` | 2021-2025 Project CHIP Authors |
|  | `src/app/server/DefaultTermsAndConditionsProvider.cpp` | 2024 Project CHIP Authors |
| `cluster/core/network_commissioning_core.go` | `src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp` | 2021-2025 Project CHIP Authors |
| `cluster/core/network_commissioning_thread.go` | `src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp` | 2021-2025 Project CHIP Authors |
|  | `src/platform/OpenThread/GenericNetworkCommissioningThreadDriver.cpp` | 2021 Project CHIP Authors |
|  | `src/platform/OpenThread/GenericNetworkCommissioningThreadDriver.h` | 2021 Project CHIP Authors |
| `cluster/core/network_commissioning_wifi.go` | `src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp` | 2021-2025 Project CHIP Authors |
| `cluster/core/operational_credentials.go` | `src/controller/CHIPDeviceController.cpp` | 2020-2024 Project CHIP Authors; 2013-2017 Nest Labs, Inc |
| `cluster/core/operational_credentials_keystore.go` | `src/crypto/PersistentStorageOperationalKeystore.cpp` | 2022 Project CHIP Authors |
| `cluster/core/test_event_triggers.go` | `src/app/icd/server/ICDManager.cpp` | 2023 Project CHIP Authors |
| `cluster/core/time_synchronization_client.go` | `src/app/clusters/time-synchronization-server/TimeSynchronizationCluster.cpp` | 2023-2025 Project CHIP Authors |
| `cluster/core/time_synchronization_features.go` | `src/app/clusters/time-synchronization-server/DefaultTimeSyncDelegate.cpp` | 2023 Project CHIP Authors |
|  | `src/app/clusters/time-synchronization-server/TimeSynchronizationCluster.cpp` | 2023-2025 Project CHIP Authors |
| `cluster/core/wifi_network_diagnostics.go` | `src/app/clusters/wifi-network-diagnostics-server/WiFiNetworkDiagnosticsCluster.cpp` | Project CHIP Authors |
| `cluster/energy/commoditymetering.go` | `src/app/clusters/commodity-metering-server/CommodityMeteringCluster.cpp` | 2026 Project CHIP Authors |
| `cluster/energy/commodityprice.go` | `src/app/clusters/commodity-price-server/CommodityPriceCluster.cpp` | 2026 Project CHIP Authors |
|  | `src/app/clusters/commodity-price-server/CommodityPriceCluster.h` | 2026 Project CHIP Authors |
| `cluster/energy/commoditytariff.go` | `src/app/clusters/commodity-tariff-server/CommodityTariffAttrsDataMgmt.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/commodity-tariff-server/CommodityTariffAttrsDataMgmt.h` | 2025 Project CHIP Authors |
|  | `src/app/clusters/commodity-tariff-server/CommodityTariffConsts.h` | 2025 Project CHIP Authors |
|  | `src/app/clusters/commodity-tariff-server/commodity-tariff-server.cpp` | 2025 Project CHIP Authors |
| `cluster/energy/devicemanagement.go` | `examples/energy-management/device-energy-management/src/DeviceEnergyManagementDelegateImpl.cpp` | 2023-2024 Project CHIP Authors |
|  | `src/app/clusters/device-energy-management-server/DeviceEnergyManagementCluster.cpp` | 2023-2025 Project CHIP Authors |
| `cluster/energy/evse.go` | `examples/evse-app/evse-common/src/EnergyEvseDelegateImpl.cpp` | 2023-2024 Project CHIP Authors |
|  | `examples/evse-app/evse-common/src/EnergyEvseTargetsStore.cpp` | 2024 Project CHIP Authors |
|  | `src/app/clusters/energy-evse-server/EnergyEvseCluster.cpp` | 2023 Project CHIP Authors |
| `cluster/energy/gridconditions.go` | `src/app/clusters/electrical-grid-conditions-server/electrical-grid-conditions-server.cpp` | 2025 Project CHIP Authors |
| `cluster/energy/test_event_triggers.go` | `src/app/clusters/commodity-tariff-server/CommodityTariffTestEventTriggerHandler.h` | 2025 Project CHIP Authors |
|  | `src/app/clusters/device-energy-management-server/DeviceEnergyManagementTestEventTriggerHandler.h` | 2024 Project CHIP Authors |
|  | `src/app/clusters/energy-evse-server/EnergyEvseTestEventTriggerHandler.h` | 2023 Project CHIP Authors |
|  | `src/app/clusters/water-heater-management-server/WaterHeaterManagementTestEventTriggerHandler.h` | 2024 Project CHIP Authors |
| `cluster/energy/waterheater.go` | `src/app/clusters/water-heater-management-server/WaterHeaterManagementCluster.cpp` | 2024 Project CHIP Authors |
| `cluster/fan/fancontrol_server.go` | `src/app/clusters/fan-control-server/FanControlCluster.cpp` | 2022-2026 Project CHIP Authors |
| `cluster/filter/filter.go` | `src/app/clusters/resource-monitoring-server/ResourceMonitoringCluster.cpp` | 2023-2025 Project CHIP Authors |
| `cluster/jointfabric/administrator.go` | `examples/jf-admin-app/jfa-common/src/JFAManagerBase.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/joint-fabric-administrator-server/joint-fabric-administrator-server.cpp` | 2025 Project CHIP Authors |
|  | `src/app/server/JointFabricAdministrator.h` | 2025 Project CHIP Authors |
| `cluster/jointfabric/commissionee.go` | `src/app/clusters/joint-fabric-administrator-server/JCMCommissionee.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/joint-fabric-administrator-server/JCMCommissionee.h` | 2025 Project CHIP Authors |
| `cluster/jointfabric/datastore.go` | `src/app/server/JointFabricDatastore.h` | 2025 Project CHIP Authors |
| `cluster/jointfabric/datastore_entries.go` | `src/app/server/JointFabricDatastore.cpp` | 2025 Project CHIP Authors |
|  | `src/app/server/JointFabricDatastore.h` | 2025 Project CHIP Authors |
| `cluster/jointfabric/datastore_ops.go` | `src/app/server/JointFabricDatastore.cpp` | 2025 Project CHIP Authors |
| `cluster/jointfabric/datastore_refresh.go` | `src/app/server/JointFabricDatastore.cpp` | 2025 Project CHIP Authors |
| `cluster/jointfabric/jcm_attempt.go` | `src/app/clusters/joint-fabric-administrator-server/JCMAttemptOwner.h` | 2025 Project CHIP Authors |
| `cluster/modebase/modebase_server.go` | `examples/all-clusters-app/all-clusters-common/src/rvc-modes.cpp` | 2023-2026 Project CHIP Authors |
| `cluster/netinfra/threaddir.go` | `src/app/clusters/thread-network-directory-server/ThreadNetworkDirectoryCluster.cpp` | 2024 Project CHIP Authors |
| `cluster/netinfra/wifimgmt.go` | `src/app/clusters/wifi-network-management-server/WiFiNetworkManagementCluster.cpp` | 2024-2026 Project CHIP Authors |
|  | `src/app/clusters/wifi-network-management-server/WiFiNetworkManagementCluster.h` | 2024-2026 Project CHIP Authors |
| `cluster/sensing/ambient.go` | `src/app/clusters/ambient-context-sensing-server/AmbientContextSensingCluster.cpp` | 2026 Project CHIP Authors |
|  | `src/app/clusters/ambient-context-sensing-server/AmbientContextSensingCluster.h` | 2026 Project CHIP Authors |
|  | `src/app/clusters/ambient-context-sensing-server/AmbientContextSensingDelegate.h` | 2026 Project CHIP Authors |
| `cluster/sensing/occupancy.go` | `src/app/clusters/occupancy-sensor-server/OccupancySensingCluster.cpp` | 2025 Project CHIP Authors |
| `cluster/spec/cameraavsettingsuserlevelmanagement/server_gen.go` | `src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementCluster.h` | 2025 Project CHIP Authors |
|  | `src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementLogic.h` | 2025 Project CHIP Authors |
| `cluster/spec/cameraavstreammanagement/server_gen.go` | `src/app/clusters/camera-av-stream-management-server/CameraAVStreamManagementCluster.h` | 2025 Project CHIP Authors |
| `cluster/spec/deviceenergymanagement/server_gen.go` | `examples/energy-management/device-energy-management/include/DEMManufacturerDelegate.h` | 2024 Project CHIP Authors |
| `cluster/spec/jointfabricadministrator/server_gen.go` | `src/app/server/JointFabricAdministrator.h` | 2025 Project CHIP Authors |
|  | `src/credentials/jcm/VendorIdVerificationClient.h` | 2025 Project CHIP Authors |
| `cluster/spec/jointfabricdatastore/server_gen.go` | `src/app/server/JointFabricDatastore.h` | 2025 Project CHIP Authors |
| `cluster/spec/json.go` | `examples/chip-tool/commands/clusters/CustomArgument.h` | 2022 Project CHIP Authors |
| `cluster/spec/microwaveovencontrol/server_gen.go` | `src/app/clusters/microwave-oven-control-server/AppDelegate.h` | 2026 Project CHIP Authors |
|  | `src/app/clusters/microwave-oven-control-server/IntegrationDelegate.h` | 2026 Project CHIP Authors |
| `cluster/spec/pushavstreamtransport/server_gen.go` | `src/app/clusters/push-av-stream-transport-server/push-av-stream-transport-delegate.h` | 2025 Project CHIP Authors |
| `cluster/spec/threadborderroutermanagement/server_gen.go` | `src/app/clusters/thread-border-router-management-server/ThreadBorderRouterManagementDelegate.h` | 2026 Project CHIP Authors |
| `cluster/spec/webrtctransportprovider/server_gen.go` | `src/app/clusters/webrtc-transport-provider-server/WebRTCTransportProviderCluster.h` | 2025 Project CHIP Authors |
| `cluster/thermo/setpoints.go` | `src/app/clusters/thermostat-server/Setpoints.cpp` | 2026 Project CHIP Authors |
|  | `src/app/clusters/thermostat-server/Setpoints.h` | 2026 Project CHIP Authors |
| `cluster/thermo/temperaturecontrol.go` | `src/app/clusters/temperature-control-server/TemperatureControlCluster.cpp` | 2023-2026 Project CHIP Authors |
| `cluster/threadbr/diagnostics.go` | `src/app/clusters/thread-network-diagnostics-server/DirectThreadNetworkDiagnosticsProvider.cpp` | 2024-2026 Project CHIP Authors |
| `cluster/threadbr/management.go` | `src/app/clusters/thread-border-router-management-server/ThreadBorderRouterManagementCluster.cpp` | 2026 Project CHIP Authors |
| `cluster/tls/certificates.go` | `examples/all-clusters-app/all-clusters-common/src/tls-certificate-management-instance.cpp` | 2025 Matter Authors |
|  | `src/app/clusters/tls-certificate-management-server/CertificateTableImpl.cpp` | 2025 Project CHIP Authors |
|  | `src/app/clusters/tls-certificate-management-server/TLSCertificateManagementCluster.cpp` | 2025 Project CHIP Authors |
| `cluster/tls/client.go` | `examples/all-clusters-app/all-clusters-common/src/tls-client-management-instance.cpp` | 2025 Matter Authors |
|  | `src/app/clusters/tls-client-management-server/TLSClientManagementCluster.cpp` | 2025 Project CHIP Authors |
| `contract/keystore.go` | `src/crypto/OperationalKeystore.h` | 2022 Project CHIP Authors |
| `controller/commissioner/jcm.go` | `src/controller/jcm/AutoCommissioner.cpp` | 2025 Project CHIP Authors |
|  | `src/controller/jcm/AutoCommissioner.h` | 2025 Project CHIP Authors |
|  | `src/controller/jcm/DeviceCommissioner.cpp` | 2025 Project CHIP Authors |
|  | `src/controller/jcm/DeviceCommissioner.h` | 2025 Project CHIP Authors |
| `diagreport/classify_commissionee.go` | `src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp` | 2020-2026 Project CHIP Authors; 2019 Nest Labs, Inc; 2025 NXP |
| `examples/reference-bridge/bridge_sim.go` | `examples/bridge-app/linux/main.cpp` | 2021 Project CHIP Authors |
| `examples/reference-bridge/camera.go` | `examples/camera-app/linux/src/clusters/camera-avsettingsuserlevel-mgmt/camera-avsettingsuserlevel-manager.cpp` | 2025 Project CHIP Authors |
|  | `examples/camera-app/linux/src/clusters/camera-avstream-mgmt/camera-av-stream-manager.cpp` | 2025 Project CHIP Authors |
|  | `examples/camera-app/linux/src/clusters/zone-mgmt/zone-manager.cpp` | 2025 Project CHIP Authors |
|  | `examples/camera-app/linux/src/pushav-transport/pushav-transport.cpp` | 2025 Project CHIP Authors |
| `examples/reference-bridge/camera_webrtc.go` | `examples/camera-app/linux/include/webrtc-transport.h` | 2025 Project CHIP Authors |
|  | `examples/camera-app/linux/src/clusters/webrtc-provider/webrtc-provider-manager.cpp` | 2025 Project CHIP Authors |
| `examples/reference-bridge/control.go` | `examples/all-devices-app/all-devices-common/device/types/robotic-vacuum-cleaner/impl/SimulatedRoboticVacuumCleaner.cpp` | 2026 Project CHIP Authors |
|  | `src/app/clusters/smoke-co-alarm-server/SmokeCOTestEventTriggerHandler.h` | 2023 Project CHIP Authors |
| `examples/reference-bridge/fleet_acs.go` | `examples/all-devices-app/all-devices-common/device/types/ambient-context-sensor/impl/LoggingAmbientContextSensor.cpp` | 2026 Project CHIP Authors |
| `examples/reference-bridge/fleet_closure.go` | `examples/closure-app/linux/ClosureManager.cpp` | 2025 Project CHIP Authors |
| `examples/reference-bridge/fleet_energy.go` | `examples/water-heater-app/water-heater-common/src/WaterHeaterDelegateImpl.cpp` | 2024 Project CHIP Authors |
|  | `examples/water-heater-app/water-heater-common/src/WaterHeaterManufacturer.cpp` | 2024 Project CHIP Authors |
| `examples/reference-bridge/fleet_energy_market.go` | `examples/energy-gateway-app/commodity-metering/src/CommodityMeteringEventTriggers.cpp` | 2025 Project CHIP Authors |
|  | `examples/energy-gateway-app/commodity-price/src/CommodityPriceEventTriggers.cpp` | 2025 Project CHIP Authors |
|  | `examples/energy-gateway-app/commodity-tariff/include/CommodityTariffSamples.h` | 2025 Project CHIP Authors |
|  | `examples/energy-gateway-app/commodity-tariff/src/CommodityTariffEventTriggers.cpp` | 2025 Project CHIP Authors |
|  | `examples/energy-gateway-app/electrical-grid-conditions/src/ElectricalGridConditionsEventTriggers.cpp` | 2025 Project CHIP Authors |
| `examples/reference-bridge/fleet_evse.go` | `examples/energy-management/device-energy-management/include/device-energy-management-modes.h` | 2024 Project CHIP Authors |
|  | `examples/energy-management/energy-management-triggers/DEMTestEventTriggers.cpp` | 2024 Project CHIP Authors |
|  | `examples/evse-app/evse-common/src/EVSEManufacturerImpl.cpp` | 2023-2024 Project CHIP Authors |
|  | `examples/evse-app/evse-common/src/EnergyEvseEventTriggers.cpp` | 2024 Project CHIP Authors |
| `examples/reference-bridge/fleet_kitchen.go` | `examples/all-clusters-app/all-clusters-common/include/dishwasher-mode.h` | 2023 Project CHIP Authors |
| `examples/reference-bridge/fleet_nim.go` | `examples/all-devices-app/all-devices-common/device/types/network-infrastructure-manager/impl/SimulatedNetworkInfrastructureManager.h` | 2026 Project CHIP Authors |
| `examples/reference-bridge/fleet_sensors.go` | `examples/all-clusters-app/all-clusters-common/src/soil-measurement-stub.cpp` | 2025 Project CHIP Authors |
| `examples/reference-bridge/jointfabric.go` | `src/app/server/JointFabricDatastore.h` | 2025 Project CHIP Authors |
| `examples/reference-bridge/media.go` | `examples/tv-app/tv-common/clusters/account-login/AccountLoginManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/account-login/AccountLoginManager.h` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/application-launcher/ApplicationLauncherManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/audio-output/AudioOutputManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/channel/ChannelManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/content-launcher/ContentLauncherManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/content-launcher/ContentLauncherManager.h` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/keypad-input/KeypadInputManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/low-power/LowPowerManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/media-input/MediaInputManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/media-playback/MediaPlaybackManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/media-playback/MediaPlaybackManager.h` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/target-navigator/TargetNavigatorManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/target-navigator/TargetNavigatorManager.h` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/clusters/wake-on-lan/WakeOnLanManager.cpp` | 2021 Project CHIP Authors |
|  | `examples/tv-app/tv-common/src/AppTv.cpp` | 2021-2026 Project CHIP Authors |
|  | `src/app/clusters/application-launcher-server/CodegenIntegration.cpp` | 2021 Project CHIP Authors |
| `im/subscription/manager.go` | `src/app/InteractionModelEngine.cpp` | 2020-2021 Project CHIP Authors |
| `internal/aclrule/aclrule.go` | `src/access/AccessControl.cpp` | 2021 Project CHIP Authors |
| `internal/aclsubject/aclsubject.go` | `src/lib/core/CASEAuthTag.h` | 2021-2022 Project CHIP Authors |
|  | `src/lib/core/NodeId.h` | 2021 Project CHIP Authors |
| `internal/dclfetch/dclfetch.go` | `src/credentials/attestation_verifier/DefaultDeviceAttestationVerifier.cpp` | 2021-2022 Project CHIP Authors |
| `mdns/rotating_id.go` | `src/include/platform/CHIPDeviceConfig.h` | 2020 Project CHIP Authors; 2019-2020 Google LLC; 2018 Nest Labs, Inc |
|  | `src/setup_payload/AdditionalDataPayloadGenerator.cpp` | 2021 Project CHIP Authors |
|  | `src/setup_payload/AdditionalDataPayloadGenerator.h` | 2021 Project CHIP Authors |
| `node/commissioner_reach.go` | `src/app/clusters/joint-fabric-administrator-server/JCMCommissionee.cpp` | 2025 Project CHIP Authors |
|  | `src/credentials/jcm/VendorIdVerificationClient.cpp` | 2025 Project CHIP Authors |
| `script/clustergen/declare.go` | `examples/all-devices-app/all-devices-common/device/types/network-infrastructure-manager/impl/SimulatedNetworkInfrastructureManager.h` | 2026 Project CHIP Authors |
|  | `src/app/clusters/thread-border-router-management-server/ThreadBorderRouterManagementDelegate.h` | 2026 Project CHIP Authors |
| `script/clustergen/hosts.go` | `src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementLogic.h` | 2025 Project CHIP Authors |
| `script/clustergen/hosts_jointfabric.go` | `src/app/server/JointFabricDatastore.h` | 2025 Project CHIP Authors |
| `script/clustergen/ports_camera.go` | `src/app/clusters/camera-av-settings-user-level-management-server/CameraAvSettingsUserLevelManagementCluster.h` | 2025 Project CHIP Authors |
|  | `src/app/clusters/camera-av-stream-management-server/CameraAVStreamManagementCluster.h` | 2025 Project CHIP Authors |
|  | `src/app/clusters/push-av-stream-transport-server/push-av-stream-transport-delegate.h` | 2025 Project CHIP Authors |
|  | `src/app/clusters/webrtc-transport-provider-server/WebRTCTransportProviderCluster.h` | 2025 Project CHIP Authors |
| `script/clustergen/ports_device.go` | `examples/energy-management/device-energy-management/include/DEMManufacturerDelegate.h` | 2024 Project CHIP Authors |
|  | `src/app/clusters/microwave-oven-control-server/AppDelegate.h` | 2026 Project CHIP Authors |
|  | `src/app/clusters/microwave-oven-control-server/IntegrationDelegate.h` | 2026 Project CHIP Authors |
| `script/clustergen/ports_jointfabric.go` | `src/app/clusters/joint-fabric-administrator-server/JCMCommissionee.cpp` | 2025 Project CHIP Authors |
|  | `src/app/server/JointFabricAdministrator.h` | 2025 Project CHIP Authors |
|  | `src/app/server/JointFabricDatastore.h` | 2025 Project CHIP Authors |
|  | `src/credentials/jcm/VendorIdVerificationClient.h` | 2025 Project CHIP Authors |
| `secure/attestation/testpaa.go` | `src/credentials/attestation_verifier/TestPAAStore.cpp` | 2023 Project CHIP Authors |
|  | `src/credentials/tests/CHIPAttCert_test_vectors.cpp` | 2021-2023 Project CHIP Authors |
| `secure/mattercert/decode.go` | `src/controller/CHIPDeviceController.cpp` | 2020-2024 Project CHIP Authors; 2013-2017 Nest Labs, Inc |
| `secure/mattercert/verify.go` | `src/credentials/CHIPCert.cpp` | 2020-2022 Project CHIP Authors; 2019 Google LLC; 2013-2017 Nest Labs, Inc |
| `secure/sigma/sigma.go` | `src/protocols/secure_channel/CASESession.cpp` | 2021-2022 Project CHIP Authors |
| `thread/otbr/borderrouter.go` | `src/platform/OpenThread/GenericThreadBorderRouterDelegate.cpp` | 2024 Project CHIP Authors |
| `thread/view.go` | `src/lib/support/ThreadOperationalDataset.cpp` | 2021 Project CHIP Authors |
|  | `src/lib/support/ThreadOperationalDataset.h` | 2021 Project CHIP Authors |
| `tlv/decode.go` | `src/lib/core/TLVReader.cpp` | 2020-2023 Project CHIP Authors; 2013-2017 Nest Labs, Inc |
| `transport/btp/session.go` | `src/ble/BleError.h` | 2020 Project CHIP Authors; 2015-2017 Nest Labs, Inc |
| `transport/tcp/listener.go` | `src/transport/raw/TCPConfig.h` | 2023 Project CHIP Authors |
| `wifi/wpasupplicant/bss.go` | `src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp` | 2020-2026 Project CHIP Authors; 2019 Nest Labs, Inc; 2025 NXP |
| `wifi/wpasupplicant/driver.go` | `src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp` | 2020-2026 Project CHIP Authors; 2019 Nest Labs, Inc; 2025 NXP |
|  | `src/platform/Linux/WirelessDefs.h` | 2021 Project CHIP Authors |
|  | `src/platform/Linux/WpaSupplicantClient.cpp` | 2026 Project CHIP Authors |

<!-- end of the files with portions of connectedhomeip -->

- **Ported tests:** unit tests and cases of connectedhomeip in the
  `*_chip_test.go` files (`client/jcm`, `controller/commissioner`, `device`
  and the packages under `cluster/`), in `im/invoke_parity_test.go`,
  `im/read_parity_test.go` and `im/write_parity_test.go`, and in
  `store/fabric_parity_test.go`; each names its source.
- **Extracted:** what Matter 1.7 changes in the data model (names, ids, types,
  bounds, conformance, access), read by `script/zapextract` from the ZAP
  XML cluster and device type files under `src/app/zap-templates/` and from
  `src/app/SpecificationDefinedRevisions.h`, embedded as
  `parity/preview/1.7.json`; the values of `parity/preview/1.7.fills.json` come
  from the files each entry names. Descriptions are not taken over. They reach
  a build that imports `parity/preview`, and every build through the files of
  `schema/`, `cluster/spec/` and `device/` generated from them, whose header
  names connectedhomeip beside matter.js. No value comes from
  `data_model/`; at generation time it decides which values of the XML are
  taken.
- **Mirrored:** the behaviour of cluster servers matter.js serves without
  logic of its own, and tool and controller behaviour; the Go files cite the
  connectedhomeip file and lines.
- **Test vectors:** see below.

- Source: <https://github.com/project-chip/connectedhomeip>
- Copyright: "Copyright (c) <years> Project CHIP Authors", as the headers of
  its source files state it, unless the table names another: the years above, 2021, 2022, 2025 or 2026 for the
  sources of the ported tests (`src/app/server/tests/TestJointFabricDatastore.cpp`
  carries no such line); its `LICENSE` names no holder.
- Other holders: two of the example files name "Matter Authors", and
  `src/platform/Linux/bluez/BluezEndpoint.cpp` carries a second notice,
  "Copyright (c) 2016-2019, The OpenThread Authors.", under the BSD-3-Clause
  licence, reproduced in
  [`licenses/LICENSE-openthread.txt`](./licenses/LICENSE-openthread.txt) and in
  the module `ble/bluez`, which holds the ported part.
- License: Apache License 2.0 — see [`licenses/Apache-2.0.txt`](./licenses/Apache-2.0.txt).
- Upstream `NOTICE`, reproduced verbatim (commit `043d5633`) as required by
  its own final line:
  [`licenses/NOTICE-connectedhomeip.txt`](./licenses/NOTICE-connectedhomeip.txt).

`controller/attestation/testdata/chip-commissioner-dut/vectors.json` holds
connectedhomeip's commissioner DUT attestation vectors
(`credentials/development/commissioner_dut/*/test_case_vector.json`, without
their descriptions), the
`TestCredentials-FFF1-8001.json` credentials and the CD certificates of
`credentials/development/cd-certs` at commit `043d5633` (Apache-2.0), as
hex; the file names its source. They are test data only and reach no
build of a consumer.

The tests of this module name matter.js, connectedhomeip or matterjs-server, or a
file of theirs, where a value, a case or a behaviour is from. Every such test
carries the project's notice in its copyright line, as a precaution and whether or
not it has a portion ([rule 3](./docs/reference/provenance.md#rules)). They are not
listed one by one and reach no build of a consumer.

Test vectors of connectedhomeip at commit `043d5633` also stand in these
tests, each of which names the file; they reach no build of a consumer:

| Source | Its copyright years | Used in |
| --- | --- | --- |
| `src/protocols/secure_channel/tests/CheckIn_Message_test_vectors.h` | 2023 | `icd`, `icd/checkin`, `controller/client` |
| `src/protocols/secure_channel/tests/TestCASESession.cpp` | 2021 | `secure/sigma` |
| `src/crypto/tests/TestChipCryptoPAL.cpp` | 2020-2023 | `secure/sigma`, `groups`, `bridge`, `controller`, `controller/attestation`, `mdns`, `notes/parity/matter` |
| `src/transport/tests/TestCryptoContext.cpp` | 2022 | `secure/channel` |
| `src/transport/tests/TestSessionManagerDispatch.cpp` | 2020-2021 | `secure/channel`, `transport/message`, `groups` |
| `src/controller/java/tests/matter/tlv/TlvReadWriteTest.kt` | 2023; also "Copyright (c) 2019-2023 Google LLC." | `tlv`, `conformance` |
| `credentials/test/attestation`, `credentials/test/certification-declaration`, `credentials/development/cd-certs` | none stated | `controller/attestation`, `controller/dcl`, `controller/dcl/snapshot` |

`secure/attestation/testpaa.go` holds connectedhomeip's test attestation
material, unchanged: the keys and certificates of the two test PAAs
(`src/credentials/tests/CHIPAttCert_test_vectors.cpp`, "Copyright (c) 2021-2023
Project CHIP Authors", taken over through matter.js) and the key and subject
key identifier of the test Certification Declaration signer
(`credentials/test/certification-declaration/Chip-Test-CD-Signing-Key.pem` and
`Chip-Test-CD-Signing-Cert.pem`, commit `043d5633`). The file is not test code:
it reaches every build that imports `secure/attestation`.

The CHIP data model cross-check (`internal/chipdm`,
[ADR 0015](./docs/adr/0015-chip-data-model-read-at-run-time.md)) reads
connectedhomeip's spec-derived data model, `data_model/<version>/`, from a
checkout at test time. No file of it and nothing derived from it is in this
tree or in any binary built from this module: the XML files carry a
Connectivity Standards Alliance notice that forbids publishing them or
creating derivative works from them. The XML fixtures in
`internal/chipdm/*_test.go` are written for those tests and reproduce no
CSA document.

### CSA Distributed Compliance Ledger — public root certificates

`controller/dcl/snapshot/data/` holds the production Product Attestation
Authority certificates and Certification Declaration signer certificates of
the CSA Distributed Compliance Ledger (`https://on.dcl.csa-iot.org`), as DER
files with a `SOURCE` file naming the ledger, the fetch time and the SHA-256
of every file; they are embedded in every binary that imports
`controller/dcl/snapshot` (and so `controller`, whose `ProductionTrust` loads
them). They are public root certificates whose
publication the Matter PKI Certificate Policy requires (§2.2, Table 5: PAA
certificates — Public; §4.4.2: "published in a publicly available
repository"),
<https://csa-iot.org/wp-content/uploads/2024/02/pki-certificate-policy-2025.pdf>.
connectedhomeip (Apache-2.0) commits the same certificates under
`credentials/production/`. Revocation information is not redistributed: the
CRL check stays online. The same directory holds `vendors.json`, the
ledger's public vendor records (id, name, company names, landing page,
creator address), fetched from the ledger's `/dcl/vendorinfo/vendors`.

### matterjs-server — Apache-2.0

Derived from it, at commit `9df552b`:

- **Ported:** `controller/topology` (its `NetworkTopologyService` and the
  derivation its dashboard shares, `packages/ws-client/src/topology`) and
  `controller/camera` (its stream management,
  `packages/ws-controller/src/camera`). Both reach a build that imports them.
- **Ported tests:** in `controller/camera` the
  `*_parity_matterjsserver_test.go` files, `device_fabrictest_internal_test.go`
  and `manager_fixtures_internal_test.go`; in `controller/topology`
  `build_internal_test.go` and `service_internal_test.go`. Each names its
  source.

- Source: <https://github.com/matter-js/matterjs-server>
- Copyright: Copyright 2025-2026 Open Home Foundation (`LICENSE:189`).
- License: Apache License 2.0 — see [`licenses/Apache-2.0.txt`](./licenses/Apache-2.0.txt).
  The project has no `NOTICE` file at that commit.

`controller/client/testdata/compat/` holds JSON examples from the
documentation of matterjs-server (`docs/websockets_api.md`,
<https://github.com/matter-js/matterjs-server>, Apache-2.0, commit
`a7922e85f4b94a5db94a1dbee1a02c685c2ec71d`), which the JSON value route's
tests round-trip; the directory's README names the source. They are test
data only and reach no build of a consumer.

### zigbee-herdsman-converters — MIT

`cluster/spec/colorcontrol/kelvin_to_xy.go` holds the colour-temperature table
matter.js takes from this project's `src/lib/kelvinToXy.ts` and names as its
source.

- Source: <https://github.com/Koenkk/zigbee-herdsman-converters>
- Copyright: Copyright (c) 2018 Koen Kanters
- License: MIT, reproduced in
  [`licenses/LICENSE-zigbee-herdsman-converters.txt`](./licenses/LICENSE-zigbee-herdsman-converters.txt).

### cie-rgb-converter — MIT

`RGBToXY` and `XYToRGB` of `cluster/spec/colorcontrol/colorconversion.go` hold
the formulas and matrices matter.js takes from this project's
`cie_rgb_converter.js` and names as their source. That file says that its
formulas are those of the Philips Hue developer documentation, whose
Objective-C example it transferred to JavaScript.

- Source: <https://github.com/usolved/cie-rgb-converter>
- Copyright: Copyright (c) 2017 www.usolved.net
- License: MIT, its `LICENSE.txt` at `79a9eb81abfd` reproduced in
  [`licenses/LICENSE-cie-rgb-converter.txt`](./licenses/LICENSE-cie-rgb-converter.txt).

### grandcat/zeroconf — MIT

`bindMcast4`, `bindMcast6` and `listMulticastInterfaces` of `mdns/socket.go` hold
the wildcard bind, the group join and the interface list of this project's
`connection.go`. The module does not depend on it.

- Source: <https://github.com/grandcat/zeroconf>, commit `e4f60f8`
- Copyright: Copyright (c) 2016 Stefan Smarzly, Copyright (c) 2014 Oleksandr
  Lobunets
- License: MIT, reproduced in
  [`licenses/LICENSE-grandcat-zeroconf.txt`](./licenses/LICENSE-grandcat-zeroconf.txt).

---

## Go module dependencies

The dependency graph is entirely permissive (MIT / BSD-3-Clause); there is no
copyleft (GPL / LGPL / MPL / AGPL) module in the build. Each license family
below was read from the module's own `LICENSE` file in the module cache, and
each copyright line is quoted verbatim from it.

### Linked into a build that imports this module

Measured with `go list -deps` over every package outside `script/`,
`internal/` and `examples/`, as the union over linux (amd64, arm64, arm,
386), darwin (arm64, amd64) and windows (amd64) with `CGO_ENABLED=0`
(`script/docscheck`, `TestNoticesListEveryLinkedModule`). The set differs
by platform: a linux build does not link `github.com/mattn/go-isatty` and
`github.com/ncruces/go-strftime`, a windows build does not link
`github.com/google/uuid`. The first four are the direct runtime
dependencies in `go.mod`; the rest are reached through them. `modernc.org/sqlite` is the pure-Go SQLite driver:
`store.OpenSQLite` (`store/sqlite.go`) imports it, and the node
(`node.StorePath`) and the controller (`controller.OpenDB`) open their
databases with it, so a build that imports `node` or `controller` links it
and the modules it depends on.

| Module | License |
| --- | --- |
| `filippo.io/nistec` | BSD-3-Clause |
| `github.com/miekg/dns` | BSD-3-Clause |
| `golang.org/x/net` | BSD-3-Clause |
| `modernc.org/sqlite` | BSD-3-Clause |
| `golang.org/x/sys` | BSD-3-Clause |
| `modernc.org/libc` | BSD-3-Clause |
| `modernc.org/mathutil` | BSD-3-Clause |
| `modernc.org/memory` | BSD-3-Clause |
| `github.com/dustin/go-humanize` | MIT |
| `github.com/google/uuid` | BSD-3-Clause |
| `github.com/mattn/go-isatty` | MIT |
| `github.com/ncruces/go-strftime` | MIT |
| `github.com/remyoudompheng/bigfft` | BSD-3-Clause |

### Developer tools (the guards under `script/`, never in a consumer's build)

`golang.org/x/tools` is the reachability guard's analysis library;
`golang.org/x/exp` provides `cmd/apidiff`, the API-break guard's
comparison (`make apidiff`), declared as a tool dependency in `go.mod`.
Neither is imported by a package outside `script/`.

| Module | License |
| --- | --- |
| `golang.org/x/tools` | BSD-3-Clause ("Copyright 2009 The Go Authors.") |
| `golang.org/x/exp` | BSD-3-Clause ("Copyright 2009 The Go Authors.") |
| `golang.org/x/mod`, `golang.org/x/sync` | BSD-3-Clause (their dependencies) |

To regenerate an exhaustive, machine-verified list, run a tool such as
`go-licenses report ./...` against the module graph.

### Verbatim copyright notices

```
filippo.io/nistec                  Copyright 2009 The Go Authors.
github.com/dustin/go-humanize      Copyright (c) 2005-2008  Dustin Sallings <dustin@spy.net>
github.com/google/uuid             Copyright (c) 2009,2014 Google Inc. All rights reserved.
github.com/mattn/go-isatty         Copyright (c) Yasuhiro MATSUMOTO <mattn.jp@gmail.com>
github.com/miekg/dns               Copyright (c) 2009, The Go Authors. Extensions copyright (c) 2011, Miek Gieben.
github.com/ncruces/go-strftime     Copyright (c) 2022 Nuno Cruces
github.com/remyoudompheng/bigfft   Copyright (c) 2012 The Go Authors. All rights reserved.
golang.org/x/net                   Copyright 2009 The Go Authors.
golang.org/x/sys                   Copyright 2009 The Go Authors.
modernc.org/libc                   Copyright (c) 2017 The Libc Authors. All rights reserved.
modernc.org/mathutil               Copyright (c) 2014 The mathutil Authors. All rights reserved.
modernc.org/memory                 Copyright (c) 2017 The Memory Authors. All rights reserved.
modernc.org/sqlite                 Copyright (c) 2017 The Sqlite Authors. All rights reserved.
```

One of these carries a per-module notice obligation and is therefore recorded
in full below.

### filippo.io/nistec — BSD-3-Clause

An exported build of the standard library's internal NIST P-curve
implementation. Linked into the binary and used for the P-256 point arithmetic
of the Matter SPAKE2+ handshake (`secure/spake2/spake2.go`); the stdlib
exposes no public API for the operations that handshake needs.

- Source: <https://filippo.io/nistec>
- Copyright notice (verbatim from upstream `LICENSE`):

  ```
  Copyright 2009 The Go Authors.
  ```

- License: BSD-3-Clause — the upstream text is reproduced at
  [`licenses/LICENSE-filippo.io-nistec.txt`](./licenses/LICENSE-filippo.io-nistec.txt),
  and its third clause names Google LLC and its contributors.
