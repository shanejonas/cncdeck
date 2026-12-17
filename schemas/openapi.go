// Package schemas defines CNCdeck's machine-readable OpenAPI 3.1.0 specification.
package schemas

import "encoding/json"

func schemaRef(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

func jsonContent(schema map[string]any) map[string]any {
	return map[string]any{
		"application/json": map[string]any{
			"schema": schema,
		},
	}
}

func jsonResponse(description string, schema map[string]any) map[string]any {
	return map[string]any{
		"description": description,
		"content":     jsonContent(schema),
	}
}

func jsonRequestBody(description string, schema map[string]any, required bool) map[string]any {
	return map[string]any{
		"description": description,
		"required":    required,
		"content":     jsonContent(schema),
	}
}

func pathParam(name, description string, schema map[string]any) map[string]any {
	return map[string]any{
		"name":        name,
		"in":          "path",
		"required":    true,
		"description": description,
		"schema":      schema,
	}
}

func queryParam(name, description string, required bool, schema map[string]any) map[string]any {
	return map[string]any{
		"name":        name,
		"in":          "query",
		"required":    required,
		"description": description,
		"schema":      schema,
	}
}

func headerParam(name, description string, required bool, schema map[string]any) map[string]any {
	return map[string]any{
		"name":        name,
		"in":          "header",
		"required":    required,
		"description": description,
		"schema":      schema,
	}
}

func defaultErrorResponses() map[string]any {
	return map[string]any{
		"400": jsonResponse("Invalid request input", schemaRef("ErrorResponse")),
		"401": jsonResponse("Missing or invalid API bearer token", schemaRef("ErrorResponse")),
		"403": jsonResponse("Operation disallowed by capability or origin policy", schemaRef("ErrorResponse")),
		"404": jsonResponse("Requested resource was not found", schemaRef("ErrorResponse")),
		"409": jsonResponse("Machine busy, halted, or state conflict", schemaRef("ErrorResponse")),
	}
}

func withErrors(responses map[string]any) map[string]any {
	out := make(map[string]any, len(responses)+5)
	for k, v := range defaultErrorResponses() {
		out[k] = v
	}
	for k, v := range responses {
		out[k] = v
	}
	return out
}

func op(tag, operationID, summary, description string, params []map[string]any, reqBody map[string]any, responses map[string]any) map[string]any {
	entry := map[string]any{
		"tags":        []string{tag},
		"operationId": operationID,
		"summary":     summary,
		"responses":   withErrors(responses),
	}
	if description != "" {
		entry["description"] = description
	}
	if len(params) > 0 {
		entry["parameters"] = params
	}
	if reqBody != nil {
		entry["requestBody"] = reqBody
	}
	return entry
}

func arrayOf(item map[string]any) map[string]any {
	return map[string]any{
		"type":  "array",
		"items": item,
	}
}

func freeObject() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": true,
	}
}

func stringType() map[string]any  { return map[string]any{"type": "string"} }
func integerType() map[string]any { return map[string]any{"type": "integer"} }
func numberType() map[string]any  { return map[string]any{"type": "number"} }
func boolType() map[string]any    { return map[string]any{"type": "boolean"} }

// OpenAPISpec returns a fresh OpenAPI 3.1.0 specification describing CNCdeck's
// REST API, server-sent event stream, CamCraft export endpoints, visual
// checkpoints, and Streamable HTTP MCP interface.
func OpenAPISpec() map[string]any {
	return map[string]any{
		"openapi":           "3.1.0",
		"jsonSchemaDialect": "https://spec.openapis.org/oas/3.1/dialect/base",
		"info": map[string]any{
			"title":   "CNCdeck API",
			"version": "1.0.0",
			"summary": "Carvera Air CNC controller REST API, SSE telemetry stream, and MCP endpoint",
			"description": "Machine-readable OpenAPI 3.1.0 contract for CNCdeck covering Carvera Air status, " +
				"file and job management, workspace setup and 3D dexel cut simulation, feed-rate optimization, " +
				"tool library, autonomy policy and approvals, multi-operation setup sheets, live machining, " +
				"EXT SSR vacuum, telemetry watchdog and flight recordings, probing metrology, CamCraft exports, " +
				"automated visual checkpoints, and Streamable HTTP MCP.",
		},
		"servers": []map[string]any{
			{
				"url":         "http://127.0.0.1:8080",
				"description": "Local CNCdeck HTTP daemon",
			},
		},
		"security": []map[string]any{
			{"bearerAuth": []string{}},
		},
		"tags": []map[string]any{
			{"name": "Core", "description": "Machine status, readiness, identity, diagnostics, SSE events, and schema discovery"},
			{"name": "Files & Jobs", "description": "SD card file transfers, job preparation, execution, and machine control"},
			{"name": "Configuration & Firmware", "description": "Controller configuration snapshots, machine profiles, G-code preflight, and firmware"},
			{"name": "Workspace & Simulation", "description": "Workspace geometry, fixtures, workholding presets, BVH clearance, dexel cut simulation, feed optimization, and multi-op IPS"},
			{"name": "Tool Library", "description": "Persistent cutter and probe definitions including threadmill tools"},
			{"name": "Autonomy & Approvals", "description": "5-level agent autonomy policy and human-in-the-loop approval queue"},
			{"name": "Setup Sheets", "description": "Multi-operation machining setup sheets and operation state tracking"},
			{"name": "Machining", "description": "Manual control, stock probing, general probing routines, overrides, MDI, reviewed job start, and restart-from-line"},
			{"name": "Vacuum & Telemetry", "description": "Native EXT SSR vacuum control, live telemetry ring buffer, spindle watchdog, and flight recordings"},
			{"name": "Metrology", "description": "Probe stylus calibration, stock skew probing, FAI reports, Z auto-leveling surface maps, and XY G-code rotation"},
			{"name": "CamCraft", "description": "Export machine, tool library, and fixture geometry bundles for CamCraft"},
			{"name": "Vision & Camera", "description": "Automated visual checkpoints and live camera snapshot proxy"},
			{"name": "MCP", "description": "Streamable HTTP Model Context Protocol endpoint"},
		},
		"paths": buildPaths(),
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{
					"type":        "http",
					"scheme":      "bearer",
					"description": "Bearer API token configured on the CNCdeck daemon (required when authentication is enabled).",
				},
			},
			"schemas": buildSchemas(),
		},
	}
}

// OpenAPIJSON serializes CNCdeck's OpenAPI 3.1.0 specification as indented JSON.
func OpenAPIJSON() ([]byte, error) {
	return json.MarshalIndent(OpenAPISpec(), "", "  ")
}

func buildPaths() map[string]any {
	idempotencyHeader := headerParam("Idempotency-Key", "Caller-chosen 1–200 character key preventing duplicate execution", false, stringType())
	idPath := pathParam("id", "Resource identifier", stringType())

	return map[string]any{
		// ---------------------------------------------------------------------
		// Core
		// ---------------------------------------------------------------------
		"/status": map[string]any{
			"get": op("Core", "getStatus", "Get controller status",
				"Returns the latest cached machine status snapshot, or polls the controller when refresh=true.",
				[]map[string]any{queryParam("refresh", "Poll the controller for a fresh status frame when set to true", false, boolType())},
				nil,
				map[string]any{"200": jsonResponse("Current machine status", schemaRef("Status"))}),
		},
		"/readiness": map[string]any{
			"get": op("Core", "getReadiness", "Inspect machine readiness",
				"Evaluates connectivity, homing state, capability, and preflight readiness checks.",
				nil, nil,
				map[string]any{"200": jsonResponse("Machine readiness report", freeObject())}),
		},
		"/identity": map[string]any{
			"get": op("Core", "getIdentity", "Query machine model and firmware version",
				"Queries the Carvera Air model and firmware version strings directly from the controller.",
				nil, nil,
				map[string]any{"200": jsonResponse("Machine model and firmware version", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"model":   stringType(),
						"version": stringType(),
					},
				})}),
		},
		"/diagnostic": map[string]any{
			"get": op("Core", "getDiagnostic", "Read raw controller diagnostics",
				"Queries the controller diagnose frame and returns the raw diagnostic payload.",
				nil, nil,
				map[string]any{"200": jsonResponse("Raw diagnostic response", map[string]any{
					"type":       "object",
					"properties": map[string]any{"raw": stringType()},
				})}),
		},
		"/events": map[string]any{
			"get": op("Core", "streamEvents", "Stream server-sent controller events",
				"Streams live CNCdeck events over text/event-stream, including status, telemetry, watchdog alerts, approvals, FAI reports, and vision_checkpoint events.",
				[]map[string]any{headerParam("Last-Event-ID", "Resume event stream after this event sequence ID", false, stringType())},
				nil,
				map[string]any{
					"200": map[string]any{
						"description": "Server-sent event stream",
						"content": map[string]any{
							"text/event-stream": map[string]any{
								"schema": stringType(),
							},
						},
					},
				}),
		},
		"/openapi.json": map[string]any{
			"get": op("Core", "getOpenAPISpec", "Retrieve OpenAPI 3.1.0 specification",
				"Returns CNCdeck's complete machine-readable OpenAPI 3.1.0 JSON schema.",
				nil, nil,
				map[string]any{"200": jsonResponse("OpenAPI 3.1.0 document", freeObject())}),
		},

		// ---------------------------------------------------------------------
		// Files & Jobs
		// ---------------------------------------------------------------------
		"/files": map[string]any{
			"get": op("Files & Jobs", "listFiles", "List controller SD files",
				"Lists files in CNCdeck's configured SD directory on the Carvera controller.",
				nil, nil,
				map[string]any{"200": jsonResponse("Controller file listing", arrayOf(freeObject()))}),
			"post": op("Files & Jobs", "uploadFile", "Upload a G-code file to controller storage",
				"Uploads raw file bytes to the configured Carvera SD directory and verifies checksum.",
				[]map[string]any{queryParam("name", "Filename within CNCdeck's SD directory", true, stringType())},
				map[string]any{
					"description": "Raw G-code file contents",
					"required":    true,
					"content": map[string]any{
						"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						"text/plain":               map[string]any{"schema": stringType()},
					},
				},
				map[string]any{"200": jsonResponse("Uploaded file metadata", freeObject())}),
			"delete": op("Files & Jobs", "deleteFile", "Delete a service-owned file from controller storage",
				"Deletes a file previously uploaded by CNCdeck from the Carvera SD card.",
				[]map[string]any{queryParam("path", "Full SD path of the file to delete", true, stringType())},
				nil,
				map[string]any{"200": jsonResponse("Deletion status", map[string]any{
					"type":       "object",
					"properties": map[string]any{"deleted": boolType()},
				})}),
		},
		"/files/content": map[string]any{
			"get": op("Files & Jobs", "downloadFile", "Download a service-owned file from controller storage",
				"Downloads raw bytes of a service-owned file from the Carvera SD card.",
				[]map[string]any{queryParam("path", "Full SD path of the file to download", true, stringType())},
				nil,
				map[string]any{
					"200": map[string]any{
						"description": "Raw file bytes",
						"content": map[string]any{
							"application/octet-stream": map[string]any{
								"schema": map[string]any{"type": "string", "format": "binary"},
							},
						},
					},
				}),
		},
		"/jobs": map[string]any{
			"get": op("Files & Jobs", "listJobs", "List persisted machining jobs",
				"Returns all recorded machining jobs persisted in SQLite.",
				nil, nil,
				map[string]any{"200": jsonResponse("List of job records", arrayOf(schemaRef("Record")))}),
			"post": op("Files & Jobs", "prepareJob", "Upload and prepare a machining job",
				"Inspects, uploads, verifies, and registers a G-code program as a ready job record.",
				[]map[string]any{
					queryParam("name", "Program filename", true, stringType()),
					idempotencyHeader,
				},
				map[string]any{
					"description": "Raw G-code program bytes",
					"required":    true,
					"content": map[string]any{
						"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						"text/plain":               map[string]any{"schema": stringType()},
					},
				},
				map[string]any{"202": jsonResponse("Accepted job preparation record", schemaRef("Record"))}),
		},
		"/jobs/{id}": map[string]any{
			"get": op("Files & Jobs", "getJob", "Get a machining job record",
				"Returns a single job record and its observations by ID.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Job record", schemaRef("Record"))}),
		},
		"/jobs/{id}/{action}": map[string]any{
			"post": op("Files & Jobs", "jobAction", "Control a machining job",
				"Performs start, pause, resume, or abort on a machining job.",
				[]map[string]any{
					idPath,
					pathParam("action", "Job control action", map[string]any{
						"type": "string",
						"enum": []string{"start", "pause", "resume", "abort", "cancel"},
					}),
					idempotencyHeader,
				},
				nil,
				map[string]any{
					"200": jsonResponse("Updated job record", schemaRef("Record")),
					"202": jsonResponse("Accepted job start record", schemaRef("Record")),
				}),
		},
		"/operations/{id}": map[string]any{
			"get": op("Files & Jobs", "getOperation", "Get an asynchronous operation record",
				"Returns status and observations for an operation record created by an asynchronous endpoint.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Operation record", schemaRef("Record"))}),
		},
		"/control/{action}": map[string]any{
			"post": op("Files & Jobs", "realtimeControl", "Send real-time machine control signal",
				"Dispatches real-time hold (!), resume (~), or halt (0x18) directly to the Carvera controller.",
				[]map[string]any{pathParam("action", "Real-time control command", map[string]any{
					"type": "string",
					"enum": []string{"hold", "resume", "halt"},
				})},
				nil,
				map[string]any{"200": jsonResponse("Control action outcome", freeObject())}),
		},
		"/commands": map[string]any{
			"post": op("Files & Jobs", "runSimulatorCommand", "Execute raw command on simulator",
				"Sends a single command line in simulator mode.",
				nil,
				jsonRequestBody("Single command payload", map[string]any{
					"type":       "object",
					"required":   []string{"command"},
					"properties": map[string]any{"command": stringType()},
				}, true),
				map[string]any{"200": jsonResponse("Command response", freeObject())}),
		},
		"/probes/plan": map[string]any{
			"post": op("Files & Jobs", "planProbe", "Preview a standalone probe plan",
				"Computes expected commands and safety checks for a standalone probe specification.",
				nil,
				jsonRequestBody("Probe specification", freeObject(), true),
				map[string]any{"200": jsonResponse("Probe plan", freeObject())}),
		},
		"/probes": map[string]any{
			"post": op("Files & Jobs", "executeProbe", "Execute a standalone probe operation",
				"Starts a standalone probe operation in simulator mode.",
				[]map[string]any{idempotencyHeader},
				jsonRequestBody("Probe specification", freeObject(), true),
				map[string]any{"202": jsonResponse("Accepted probe operation", schemaRef("Record"))}),
		},
		"/motion/arm": map[string]any{
			"post": op("Files & Jobs", "armMotion", "Arm motion window",
				"Arms a short-lived motion confirmation window for simulator motion endpoints.",
				nil, nil,
				map[string]any{"200": jsonResponse("Armed motion state", freeObject())}),
		},
		"/motion/home/plan": map[string]any{
			"get": op("Files & Jobs", "planHome", "Preview homing plan",
				"Returns the homing command sequence without sending commands to the controller.",
				nil, nil,
				map[string]any{"200": jsonResponse("Homing plan", freeObject())}),
		},
		"/motion/home": map[string]any{
			"post": op("Files & Jobs", "homeMachine", "Home machine axes",
				"Starts an axis homing operation.",
				[]map[string]any{idempotencyHeader}, nil,
				map[string]any{"202": jsonResponse("Accepted homing operation", schemaRef("Record"))}),
		},
		"/motion/move/plan": map[string]any{
			"post": op("Files & Jobs", "planMove", "Preview a relative or absolute move",
				"Validates a move specification and returns the planned motion without moving hardware.",
				nil,
				jsonRequestBody("Move specification", freeObject(), true),
				map[string]any{"200": jsonResponse("Planned move", freeObject())}),
		},
		"/motion/move": map[string]any{
			"post": op("Files & Jobs", "executeMove", "Execute a planned move",
				"Dispatches an armed motion move operation.",
				[]map[string]any{idempotencyHeader},
				jsonRequestBody("Move specification", freeObject(), true),
				map[string]any{"202": jsonResponse("Accepted move operation", schemaRef("Record"))}),
		},

		// ---------------------------------------------------------------------
		// Configuration & Firmware
		// ---------------------------------------------------------------------
		"/configuration": map[string]any{
			"get": op("Configuration & Firmware", "listConfigurations", "List saved controller configuration backups",
				"Returns stored Carvera configuration backups.",
				nil, nil,
				map[string]any{"200": jsonResponse("Configuration snapshots", arrayOf(freeObject()))}),
			"post": op("Configuration & Firmware", "backupConfiguration", "Backup controller configuration",
				"Reads config.txt and config-override from the Carvera controller and stores a snapshot.",
				nil, nil,
				map[string]any{"200": jsonResponse("Saved configuration backup", freeObject())}),
		},
		"/configuration/diff": map[string]any{
			"get": op("Configuration & Firmware", "diffConfiguration", "Compare two controller configuration backups",
				"Computes line-level differences between two saved configuration snapshots.",
				[]map[string]any{
					queryParam("before", "Baseline configuration backup ID", true, stringType()),
					queryParam("after", "Target configuration backup ID", true, stringType()),
				},
				nil,
				map[string]any{"200": jsonResponse("Configuration diff", freeObject())}),
		},
		"/configuration/{id}": map[string]any{
			"get": op("Configuration & Firmware", "getConfiguration", "Get a controller configuration backup",
				"Returns a single saved configuration snapshot by ID.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Configuration snapshot", freeObject())}),
		},
		"/profile": map[string]any{
			"get": op("Configuration & Firmware", "getProfile", "Get saved machine profile",
				"Returns the saved Carvera Air machine identity profile.",
				nil, nil,
				map[string]any{"200": jsonResponse("Saved machine profile", freeObject())}),
			"post": op("Configuration & Firmware", "saveProfile", "Save machine profile from configuration backup",
				"Pins the expected Carvera model and firmware version using a configuration snapshot.",
				nil,
				jsonRequestBody("Profile save request", map[string]any{
					"type":       "object",
					"properties": map[string]any{"configuration_id": stringType()},
				}, true),
				map[string]any{"200": jsonResponse("Saved machine profile", freeObject())}),
		},
		"/tools": map[string]any{
			"get": op("Configuration & Firmware", "inspectControllerTools", "Inspect controller tool state",
				"Queries active tool number, tool length offset, and modal state from the controller.",
				nil, nil,
				map[string]any{"200": jsonResponse("Controller tool state", freeObject())}),
		},
		"/tools/check": map[string]any{
			"post": op("Configuration & Firmware", "checkTools", "Verify tool readiness",
				"Checks active tool and length offset state against a tool check specification.",
				nil,
				jsonRequestBody("Tool check specification", freeObject(), true),
				map[string]any{"200": jsonResponse("Tool check result", freeObject())}),
		},
		"/probes/check": map[string]any{
			"post": op("Configuration & Firmware", "checkProbe", "Verify probe readiness",
				"Checks probe readiness for a specified probe_type.",
				nil,
				jsonRequestBody("Probe check specification", freeObject(), true),
				map[string]any{"200": jsonResponse("Probe check result", freeObject())}),
		},
		"/input-checks": map[string]any{
			"post": op("Configuration & Firmware", "beginInputCheck", "Start an electrical input check",
				"Starts a guided endstop or probe trigger input verification session.",
				nil,
				jsonRequestBody("Input check request", map[string]any{
					"type":       "object",
					"required":   []string{"input"},
					"properties": map[string]any{"input": stringType()},
				}, true),
				map[string]any{"200": jsonResponse("Input check record", schemaRef("Record"))}),
		},
		"/input-checks/{id}": map[string]any{
			"get": op("Configuration & Firmware", "getInputCheck", "Get an input check record",
				"Returns observations collected during an electrical input check.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Input check record", schemaRef("Record"))}),
		},
		"/input-checks/{id}/samples": map[string]any{
			"post": op("Configuration & Firmware", "sampleInputCheck", "Record an electrical input sample",
				"Samples the controller diagnostic input bit for the requested state (idle or triggered).",
				[]map[string]any{idPath},
				jsonRequestBody("Input sample state", map[string]any{
					"type":       "object",
					"required":   []string{"state"},
					"properties": map[string]any{"state": stringType()},
				}, true),
				map[string]any{"200": jsonResponse("Updated input check record", schemaRef("Record"))}),
		},
		"/gcode/inspect": map[string]any{
			"post": op("Configuration & Firmware", "inspectGCode", "Inspect raw G-code",
				"Parses G-code syntax, tools, bounds, feeds, and safety checks without consulting live controller offsets.",
				nil,
				map[string]any{
					"description": "Raw G-code bytes",
					"required":    true,
					"content": map[string]any{
						"text/plain":               map[string]any{"schema": stringType()},
						"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
					},
				},
				map[string]any{"200": jsonResponse("G-code inspection report", freeObject())}),
		},
		"/gcode/preflight": map[string]any{
			"post": op("Configuration & Firmware", "preflightGCode", "Run live G-code preflight",
				"Inspects G-code against live Carvera controller offsets, travel envelope, and workspace setup.",
				nil,
				map[string]any{
					"description": "Raw G-code bytes",
					"required":    true,
					"content": map[string]any{
						"text/plain":               map[string]any{"schema": stringType()},
						"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
					},
				},
				map[string]any{"200": jsonResponse("Live G-code preflight report", freeObject())}),
		},
		"/firmware/updates": map[string]any{
			"get": op("Configuration & Firmware", "checkFirmwareUpdates", "Check available Carvera firmware updates",
				"Checks upstream or community Carvera firmware releases.",
				[]map[string]any{queryParam("source", "Firmware release source channel", false, stringType())},
				nil,
				map[string]any{"200": jsonResponse("Available firmware releases", freeObject())}),
		},
		"/firmware/operations": map[string]any{
			"get": op("Configuration & Firmware", "listFirmwareOperations", "List firmware maintenance operations",
				"Returns history of firmware download and installation records.",
				nil, nil,
				map[string]any{"200": jsonResponse("Firmware operations", arrayOf(schemaRef("Record")))}),
		},
		"/firmware/downloads": map[string]any{
			"post": op("Configuration & Firmware", "downloadFirmware", "Download a Carvera firmware image",
				"Downloads and verifies a firmware binary into CNCdeck's firmware directory.",
				nil,
				jsonRequestBody("Firmware download request", map[string]any{
					"type":     "object",
					"required": []string{"source", "version"},
					"properties": map[string]any{
						"source":  stringType(),
						"version": stringType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Downloaded firmware metadata", freeObject())}),
		},
		"/firmware/installations": map[string]any{
			"post": op("Configuration & Firmware", "installFirmware", "Install firmware onto the controller",
				"Uploads and flashes a verified firmware binary when firmware-maintenance capability is enabled.",
				[]map[string]any{idempotencyHeader},
				jsonRequestBody("Firmware installation specification", freeObject(), true),
				map[string]any{"202": jsonResponse("Accepted firmware installation record", schemaRef("Record"))}),
		},
		"/firmware/installations/{id}/verify": map[string]any{
			"post": op("Configuration & Firmware", "verifyFirmware", "Verify installed controller firmware",
				"Re-queries controller identity after reboot to confirm the target firmware version is running.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Firmware verification record", schemaRef("Record"))}),
		},

		// ---------------------------------------------------------------------
		// Workspace & Simulation
		// ---------------------------------------------------------------------
		"/workspace": map[string]any{
			"get": op("Workspace & Simulation", "getWorkspace", "Get active workspace setup",
				"Returns the saved Carvera Air workspace setup including table plate, fixtures, stock, and work origin.",
				nil, nil,
				map[string]any{"200": jsonResponse("Workspace setup", freeObject())}),
			"put": op("Workspace & Simulation", "saveWorkspace", "Save workspace setup",
				"Validates and persists a new workspace setup revision.",
				nil,
				jsonRequestBody("Workspace setup definition", freeObject(), true),
				map[string]any{"200": jsonResponse("Saved workspace setup", freeObject())}),
		},
		"/workspace/catalog": map[string]any{
			"get": op("Workspace & Simulation", "getWorkspaceCatalog", "Get fixture and hardware catalog",
				"Returns built-in table plates, vises, jaws, and accessories.",
				nil, nil,
				map[string]any{"200": jsonResponse("Workspace hardware catalog", freeObject())}),
		},
		"/workspace/history": map[string]any{
			"get": op("Workspace & Simulation", "getWorkspaceHistory", "List workspace setup revisions",
				"Returns persisted workspace setup revision history.",
				nil, nil,
				map[string]any{"200": jsonResponse("Workspace history", arrayOf(freeObject()))}),
		},
		"/workspace/fixtures": map[string]any{
			"get": op("Workspace & Simulation", "listWorkspaceFixtures", "List supported fixture presets",
				"Returns available workspace fixture definitions.",
				nil, nil,
				map[string]any{"200": jsonResponse("Fixture catalog", arrayOf(freeObject()))}),
		},
		"/workspace/fixtures/preview": map[string]any{
			"post": op("Workspace & Simulation", "previewWorkspaceFixture", "Preview fixture placement",
				"Computes fixture geometry and table placement without mutating saved workspace state.",
				nil,
				jsonRequestBody("Fixture placement request", freeObject(), true),
				map[string]any{"200": jsonResponse("Fixture preview", freeObject())}),
		},
		"/workspace/workholding/presets": map[string]any{
			"get": op("Workspace & Simulation", "listWorkholdingPresets", "List Carvera Air workholding presets",
				"Returns built-in workholding presets (SMW fixture plate, Mod Vise, low-profile clamps, soft jaws, L-brackets).",
				nil, nil,
				map[string]any{"200": jsonResponse("Workholding presets", arrayOf(freeObject()))}),
		},
		"/workspace/workholding/mesh-clearance": map[string]any{
			"post": op("Workspace & Simulation", "checkMeshClearance", "Check toolpath clearance against fixture meshes",
				"Runs BVH triangle-mesh collision and minimum-clearance analysis between G-code moves, tool/holder envelope, and active workspace fixture meshes.",
				nil,
				jsonRequestBody("Mesh clearance request", map[string]any{
					"type":     "object",
					"required": []string{"program"},
					"properties": map[string]any{
						"program": stringType(),
						"tool":    freeObject(),
					},
				}, true),
				map[string]any{"200": jsonResponse("BVH mesh clearance report", schemaRef("ClearanceReport"))}),
		},
		"/workspace/preflight": map[string]any{
			"post": op("Workspace & Simulation", "workspacePreflight", "Run workspace G-code preflight and clearance check",
				"Inspects a G-code program against a specific saved workspace revision including stock and fixture keepout clearance.",
				nil,
				jsonRequestBody("Workspace preflight request", map[string]any{
					"type":     "object",
					"required": []string{"revision", "program"},
					"properties": map[string]any{
						"revision": integerType(),
						"program":  stringType(),
					},
					"additionalProperties": true,
				}, true),
				map[string]any{"200": jsonResponse("Workspace preflight report", freeObject())}),
		},
		"/workspace/plans": map[string]any{
			"post": op("Workspace & Simulation", "planWorkspace", "Plan workspace measurement",
				"Computes a simulated workspace probing plan (disabled in live machining capability).",
				nil,
				jsonRequestBody("Workspace plan request", freeObject(), true),
				map[string]any{"200": jsonResponse("Workspace plan", freeObject())}),
		},
		"/workspace/measurements": map[string]any{
			"get": op("Workspace & Simulation", "listWorkspaceMeasurements", "List workspace measurements",
				"Returns persisted workspace measurement records.",
				nil, nil,
				map[string]any{"200": jsonResponse("Workspace measurements", arrayOf(freeObject()))}),
		},
		"/workspace/measurements/simulate": map[string]any{
			"post": op("Workspace & Simulation", "simulateWorkspaceMeasurement", "Simulate workspace measurement",
				"Simulates workspace coordinate probing (disabled in live machining capability).",
				nil,
				jsonRequestBody("Workspace measurement simulation request", freeObject(), true),
				map[string]any{"200": jsonResponse("Simulated measurement result", freeObject())}),
		},
		"/workspace/models": map[string]any{
			"get": op("Workspace & Simulation", "listWorkspaceModels", "List cached 3D workspace models",
				"Lists imported or downloaded STEP/STL/3MF models cached for workspace visualization and BVH clearance.",
				nil, nil,
				map[string]any{"200": jsonResponse("Cached workspace models", arrayOf(freeObject()))}),
		},
		"/workspace/models/download": map[string]any{
			"post": op("Workspace & Simulation", "downloadWorkspaceModel", "Download a catalog 3D model",
				"Downloads a catalog hardware model into the local workspace model cache.",
				nil,
				jsonRequestBody("Catalog model download request", map[string]any{
					"type":       "object",
					"required":   []string{"catalog_id"},
					"properties": map[string]any{"catalog_id": stringType()},
				}, true),
				map[string]any{"200": jsonResponse("Cached model metadata", freeObject())}),
		},
		"/workspace/models/import": map[string]any{
			"post": op("Workspace & Simulation", "importWorkspaceModel", "Import a 3D model file",
				"Imports raw STL, STEP, or 3MF bytes into the local workspace model cache.",
				[]map[string]any{queryParam("name", "Model filename", true, stringType())},
				map[string]any{
					"description": "Raw 3D model bytes",
					"required":    true,
					"content": map[string]any{
						"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
					},
				},
				map[string]any{"200": jsonResponse("Imported model metadata", freeObject())}),
		},
		"/workspace/models/{id}/original": map[string]any{
			"get": op("Workspace & Simulation", "downloadWorkspaceModelOriginal", "Download original 3D model bytes",
				"Returns the original imported file bytes for a cached workspace model.",
				[]map[string]any{idPath}, nil,
				map[string]any{
					"200": map[string]any{
						"description": "Original model bytes",
						"content": map[string]any{
							"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						},
					},
				}),
		},
		"/workspace/models/{id}/mesh": map[string]any{
			"get": op("Workspace & Simulation", "getWorkspaceModelMesh", "Get triangulated mesh for a workspace model",
				"Returns indexed triangle mesh data for rendering and BVH collision checks.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Triangulated mesh data", freeObject())}),
			"put": op("Workspace & Simulation", "saveWorkspaceModelMesh", "Store triangulated mesh for a workspace model",
				"Saves indexed triangle mesh geometry (up to 64 MiB JSON) for a cached model.",
				[]map[string]any{idPath},
				jsonRequestBody("Triangulated mesh payload", freeObject(), true),
				map[string]any{"200": jsonResponse("Saved mesh metadata", freeObject())}),
		},
		"/workspace/jaws/preview": map[string]any{
			"post": op("Workspace & Simulation", "previewJaws", "Preview vise jaw configuration",
				"Previews jaw placement and opening bounds.",
				nil, jsonRequestBody("Jaw preview request", freeObject(), true),
				map[string]any{"200": jsonResponse("Jaw preview", freeObject())}),
		},
		"/workspace/jaws/search": map[string]any{
			"post": op("Workspace & Simulation", "searchJaws", "Search valid vise jaw mounting candidates",
				"Searches table-grid hole positions for valid vise jaw placements.",
				nil, jsonRequestBody("Jaw search request", freeObject(), true),
				map[string]any{"200": jsonResponse("Ranked jaw placement candidates", freeObject())}),
		},
		"/workspace/jaws/commit": map[string]any{
			"post": op("Workspace & Simulation", "commitJawCandidate", "Commit a vise jaw placement candidate",
				"Persists a selected jaw mounting candidate into the workspace setup.",
				nil, jsonRequestBody("Jaw commit request", freeObject(), true),
				map[string]any{"200": jsonResponse("Updated workspace setup", freeObject())}),
		},
		"/workspace/jaws/clamp-report": map[string]any{
			"post": op("Workspace & Simulation", "reportJawClamp", "Record operator clamp state report",
				"Persists an operator-confirmed clamped or released report for a vise.",
				nil, jsonRequestBody("Clamp state report", freeObject(), true),
				map[string]any{"200": jsonResponse("Updated workspace setup", freeObject())}),
		},
		"/workspace/jaws/indication/position": map[string]any{
			"get": op("Workspace & Simulation", "inspectJawPosition", "Inspect fixed-jaw indication start position",
				"Evaluates fixed-jaw indication staging position for a saved workspace revision.",
				[]map[string]any{
					queryParam("revision", "Saved workspace setup revision", true, integerType()),
					queryParam("vise_id", "Vise identifier", false, stringType()),
				},
				nil,
				map[string]any{"200": jsonResponse("Fixed-jaw staging inspection", freeObject())}),
		},
		"/workspace/jaws/indication/jog-connection": map[string]any{
			"post": op("Workspace & Simulation", "jawJogConnection", "Hand off or reclaim connection for manual jogging",
				"Releases or reclaims the Carvera TCP connection around fixed-jaw indication staging.",
				nil,
				jsonRequestBody("Jog connection action", map[string]any{
					"type":       "object",
					"required":   []string{"action"},
					"properties": map[string]any{"action": stringType()},
				}, true),
				map[string]any{"200": jsonResponse("Connection handoff status", freeObject())}),
		},
		"/workspace/jaws/indication/review": map[string]any{
			"post": op("Workspace & Simulation", "reviewJawIndication", "Review fixed-jaw indication sweep",
				"Generates a reviewed fixed-jaw probing sweep before execution.",
				nil, jsonRequestBody("Jaw indication review request", freeObject(), true),
				map[string]any{"200": jsonResponse("Reviewed jaw sweep", freeObject())}),
		},
		"/workspace/jaws/indication/run": map[string]any{
			"post": op("Workspace & Simulation", "runJawIndication", "Execute a reviewed fixed-jaw indication sweep",
				"Runs a previously reviewed fixed-jaw probing sweep after operator confirmation.",
				nil, jsonRequestBody("Jaw indication run confirmation", freeObject(), true),
				map[string]any{"200": jsonResponse("Jaw indication result", freeObject())}),
		},
		"/workspace/jaws/indication/latest": map[string]any{
			"get": op("Workspace & Simulation", "latestJawReading", "Get latest fixed-jaw indication reading",
				"Returns the most recent saved fixed-jaw indication reading.",
				[]map[string]any{queryParam("vise_id", "Optional vise identifier", false, stringType())},
				nil,
				map[string]any{"200": jsonResponse("Latest jaw indication reading", freeObject())}),
		},
		"/workspace/jaws/indication/plan": map[string]any{
			"post": op("Workspace & Simulation", "planJawFace", "Plan simulated jaw face indication",
				"Plans a simulated jaw face indication sweep.",
				nil, jsonRequestBody("Jaw face request", freeObject(), true),
				map[string]any{"200": jsonResponse("Jaw face plan", freeObject())}),
		},
		"/workspace/jaws/indication/simulate": map[string]any{
			"post": op("Workspace & Simulation", "simulateJawFace", "Simulate jaw face indication",
				"Simulates fixed-jaw face probing without hardware motion.",
				nil, jsonRequestBody("Jaw face request", freeObject(), true),
				map[string]any{"200": jsonResponse("Simulated jaw face result", freeObject())}),
		},
		"/workspace/simulate-cut": map[string]any{
			"post": op("Workspace & Simulation", "simulateCut", "Run 3D dexel material removal simulation",
				"Simulates 2.5D/3D dexel material removal for a G-code program over the active workspace stock, computes MRR, depth-of-cut, chip load, Carvera Air 200 W physics warnings, playback snapshots, and optional CAD-vs-cut deviation map.",
				nil,
				jsonRequestBody("Dexel cut simulation request", map[string]any{
					"type":     "object",
					"required": []string{"program"},
					"properties": map[string]any{
						"program":          stringType(),
						"material":         stringType(),
						"resolution_mm":    numberType(),
						"use_tool_library": boolType(),
						"default_tool":     freeObject(),
						"tools":            freeObject(),
						"max_snapshots":    integerType(),
						"target_model_id":  stringType(),
						"target_mesh":      freeObject(),
						"target_pose":      freeObject(),
						"tolerance_mm":     numberType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("3D dexel cut simulation result", schemaRef("CutSimResult"))}),
		},
		"/workspace/optimize-feed": map[string]any{
			"post": op("Workspace & Simulation", "optimizeFeed", "Optimize G-code feed rates using dexel cutting physics",
				"Uses 3D dexel engagement, Kienzle cutting force, cantilever tool deflection, and Carvera Air 200 W spindle limits to scale cutting feed rates per move while preserving exact geometry.",
				nil,
				jsonRequestBody("Feed-rate optimization request", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"gcode":                 stringType(),
						"program":               stringType(),
						"material":              stringType(),
						"cell_mm":               numberType(),
						"resolution_mm":         numberType(),
						"max_cutting_force_n":   numberType(),
						"max_deflection_mm":     numberType(),
						"max_spindle_power_w":   numberType(),
						"target_engagement_deg": numberType(),
						"min_feed_scale":        numberType(),
						"max_feed_scale":        numberType(),
						"use_tool_library":      boolType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Optimized G-code and feed summary", schemaRef("FeedOptimizeResult"))}),
		},
		"/workspace/simulate-op2": map[string]any{
			"post": op("Workspace & Simulation", "simulateOp2Flip", "Simulate two-sided Op 1 to Op 2 flip and breakthrough",
				"Simulates Op 1 dexel removal, converts to a two-sided in-process stock, flips 180 degrees around X or Y, and simulates Op 2 facing/contour removal to report breakthrough cells and final thickness.",
				nil,
				jsonRequestBody("Two-sided Op 2 flip simulation request", map[string]any{
					"type":     "object",
					"required": []string{"op1_gcode", "op2_gcode"},
					"properties": map[string]any{
						"op1_gcode":        stringType(),
						"op2_gcode":        stringType(),
						"flip_axis":        map[string]any{"type": "string", "enum": []string{"X", "Y"}},
						"op2_z_offset_mm":  numberType(),
						"material":         stringType(),
						"cell_mm":          numberType(),
						"use_tool_library": boolType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Op 1, flipped two-sided stock, and Op 2 simulation result", freeObject())}),
		},
		"/workspace/fixtures/export.stl": map[string]any{
			"get": op("Workspace & Simulation", "exportWorkspaceFixturesSTL", "Export active workspace fixtures as binary STL",
				"Exports active workspace plate, vise, and clamp meshes transformed into G54 coordinates as binary STL.",
				nil, nil,
				map[string]any{
					"200": map[string]any{
						"description": "Binary STL mesh of active fixtures",
						"content": map[string]any{
							"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						},
					},
				}),
		},
		"/workspace/dexel/export.stl": map[string]any{
			"post": op("Workspace & Simulation", "exportDexelSTL", "Simulate a cut and export the machined stock as binary STL",
				"Runs 3D dexel material removal and streams the resulting watertight machined billet as a binary STL file.",
				nil,
				jsonRequestBody("Dexel STL export request", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"gcode":            stringType(),
						"program":          stringType(),
						"material":         stringType(),
						"cell_mm":          numberType(),
						"resolution_mm":    numberType(),
						"use_tool_library": boolType(),
					},
				}, true),
				map[string]any{
					"200": map[string]any{
						"description": "Watertight binary STL mesh of machined stock",
						"content": map[string]any{
							"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						},
					},
				}),
		},

		// ---------------------------------------------------------------------
		// Tool Library
		// ---------------------------------------------------------------------
		"/tool-library": map[string]any{
			"get": op("Tool Library", "listToolLibrary", "List all tools in the CNCdeck tool library",
				"Returns all persisted cutter and probe definitions ordered by tool number.",
				nil, nil,
				map[string]any{"200": jsonResponse("Tool library entries", arrayOf(schemaRef("ToolDefinition")))}),
		},
		"/tool-library/export": map[string]any{
			"get": op("Tool Library", "exportToolLibrary", "Export the CNCdeck tool library",
				"Exports the tool library in CNCdeck JSON (default), CamCraft .camtools JSON, or RFC 4180 CSV format.",
				[]map[string]any{
					queryParam("format", "Export format (default json)", false, map[string]any{
						"type": "string",
						"enum": []string{"json", "camtools", "csv"},
					}),
				},
				nil,
				map[string]any{
					"200": map[string]any{
						"description": "Exported tool library document",
						"content": map[string]any{
							"application/json": map[string]any{
								"schema": freeObject(),
							},
							"text/csv": map[string]any{
								"schema": stringType(),
							},
						},
					},
				}),
		},
		"/tool-library/import": map[string]any{
			"post": op("Tool Library", "importToolLibrary", "Bulk import tools into the CNCdeck tool library",
				"Imports cutters from Fusion 360 .tools ZIP archives, Fusion 360 JSON, CamCraft .camtools JSON, CNCdeck JSON, or CSV (up to 4 MiB). Supports dry-run preview and merge, replace, or skip_existing modes while leaving built-in probes T0 and T999990 untouched.",
				[]map[string]any{
					headerParam("X-CNCdeck-Raw-Import", "Set to 1 to treat the request body as raw file bytes", false, stringType()),
					queryParam("filename", "Optional source filename hint; when set, request body is treated as raw file bytes", false, stringType()),
					queryParam("mode", "Import mode: merge (default), replace, or skip_existing", false, map[string]any{
						"type": "string",
						"enum": []string{"merge", "replace", "skip_existing"},
					}),
					queryParam("numbering", "Slot numbering strategy: preserve (default), by_kind, or sequential", false, map[string]any{
						"type": "string",
						"enum": []string{"preserve", "by_kind", "sequential"},
					}),
					queryParam("auto_assign_numbers", "Assign free 1–99 slots to missing or duplicate tool numbers when numbering=preserve", false, boolType()),
					queryParam("start_number", "Starting slot number (1–99) for sequential or auto-assigned numbering", false, integerType()),
					queryParam("dry_run", "When true, validate and preview the import without persisting changes", false, boolType()),
				},
				map[string]any{
					"description": "JSON ToolImportRequest payload or raw .tools ZIP, .camtools, .json, or .csv file bytes (up to 4 MiB)",
					"required":    true,
					"content": map[string]any{
						"application/json":         map[string]any{"schema": freeObject()},
						"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						"text/csv":                 map[string]any{"schema": stringType()},
					},
				},
				map[string]any{"200": jsonResponse("Tool import result or dry-run preview", schemaRef("ToolImportResult"))}),
		},
		"/tool-library/{number}": map[string]any{
			"get": op("Tool Library", "getToolDefinition", "Get a tool definition by number",
				"Returns a single tool library entry (0 = wired Z probe, 1–99 = cutters, 999990 = 3D probe).",
				[]map[string]any{pathParam("number", "Tool slot number", integerType())},
				nil,
				map[string]any{"200": jsonResponse("Tool definition", schemaRef("ToolDefinition"))}),
			"put": op("Tool Library", "upsertToolDefinition", "Create or update a tool definition",
				"Validates and saves a cutter or probe entry (including threadmill geometry) in the CNCdeck tool library.",
				[]map[string]any{pathParam("number", "Tool slot number", integerType())},
				jsonRequestBody("Tool definition payload", schemaRef("ToolDefinition"), true),
				map[string]any{"200": jsonResponse("Saved tool definition", schemaRef("ToolDefinition"))}),
			"delete": op("Tool Library", "deleteToolDefinition", "Delete a tool definition",
				"Removes a tool definition from the CNCdeck tool library.",
				[]map[string]any{pathParam("number", "Tool slot number", integerType())},
				nil,
				map[string]any{"200": jsonResponse("Deletion status", map[string]any{
					"type":       "object",
					"properties": map[string]any{"deleted": boolType()},
				})}),
		},

		// ---------------------------------------------------------------------
		// Autonomy & Approvals
		// ---------------------------------------------------------------------
		"/autonomy": map[string]any{
			"get": op("Autonomy & Approvals", "getAutonomyPolicy", "Get current autonomy policy",
				"Returns the persisted 5-level agent autonomy policy for the active target.",
				nil, nil,
				map[string]any{"200": jsonResponse("Autonomy policy", schemaRef("AutonomyPolicy"))}),
			"put": op("Autonomy & Approvals", "setAutonomyPolicy", "Update autonomy policy",
				"Updates the autonomy level (observe, propose, supervised_probe, supervised_run, autonomous) and jog/override/MDI limits.",
				nil,
				jsonRequestBody("Autonomy policy update", schemaRef("AutonomyPolicy"), true),
				map[string]any{"200": jsonResponse("Saved autonomy policy", schemaRef("AutonomyPolicy"))}),
		},
		"/autonomy/evaluate": map[string]any{
			"post": op("Autonomy & Approvals", "evaluateAutonomy", "Evaluate an action against autonomy policy",
				"Evaluates whether an actor may run an action class directly or must submit a human approval proposal.",
				nil,
				jsonRequestBody("Policy evaluation request", map[string]any{
					"type":     "object",
					"required": []string{"action", "actor"},
					"properties": map[string]any{
						"action": map[string]any{
							"type": "string",
							"enum": []string{"read", "plan", "upload", "manual_move", "probe", "set_wcs", "tool_change", "job_start", "override", "mdi", "firmware"},
						},
						"actor": stringType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Policy evaluation decision", schemaRef("PolicyDecision"))}),
		},
		"/approvals": map[string]any{
			"get": op("Autonomy & Approvals", "listApprovals", "List approval proposals",
				"Lists pending or historical agent action proposals, optionally filtered by lifecycle state.",
				[]map[string]any{queryParam("state", "Optional proposal state filter", false, map[string]any{
					"type": "string",
					"enum": []string{"pending", "approved", "rejected", "expired", "executing", "completed", "failed"},
				})},
				nil,
				map[string]any{"200": jsonResponse("Approval proposals", arrayOf(schemaRef("Proposal")))}),
			"post": op("Autonomy & Approvals", "createApproval", "Create an approval proposal",
				"Queues an agent-proposed machine action for human operator approval.",
				nil,
				jsonRequestBody("Proposal creation request", schemaRef("ProposalRequest"), true),
				map[string]any{"201": jsonResponse("Created proposal", schemaRef("Proposal"))}),
		},
		"/approvals/{id}": map[string]any{
			"get": op("Autonomy & Approvals", "getApproval", "Get an approval proposal by ID",
				"Returns details and current decision state for one approval proposal.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Approval proposal", schemaRef("Proposal"))}),
		},
		"/approvals/{id}/approve": map[string]any{
			"post": op("Autonomy & Approvals", "approveProposal", "Approve a pending proposal",
				"Records human operator approval for a pending proposal.",
				[]map[string]any{idPath},
				jsonRequestBody("Optional decision metadata", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"decided_by": stringType(),
						"note":       stringType(),
					},
				}, false),
				map[string]any{"200": jsonResponse("Approved proposal", schemaRef("Proposal"))}),
		},
		"/approvals/{id}/reject": map[string]any{
			"post": op("Autonomy & Approvals", "rejectProposal", "Reject a pending proposal",
				"Records human operator rejection for a pending proposal.",
				[]map[string]any{idPath},
				jsonRequestBody("Optional decision metadata", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"decided_by": stringType(),
						"note":       stringType(),
					},
				}, false),
				map[string]any{"200": jsonResponse("Rejected proposal", schemaRef("Proposal"))}),
		},

		// ---------------------------------------------------------------------
		// Setup Sheets
		// ---------------------------------------------------------------------
		"/setup-sheets": map[string]any{
			"get": op("Setup Sheets", "listSetupSheets", "List multi-operation setup sheets",
				"Returns all persisted multi-operation machining setup sheets.",
				nil, nil,
				map[string]any{"200": jsonResponse("Setup sheets", arrayOf(schemaRef("SetupSheet")))}),
			"post": op("Setup Sheets", "createSetupSheet", "Create a multi-operation setup sheet",
				"Validates and stores a new multi-operation machining setup sheet.",
				nil,
				jsonRequestBody("Setup sheet payload", schemaRef("SetupSheet"), true),
				map[string]any{"200": jsonResponse("Saved setup sheet", schemaRef("SetupSheet"))}),
		},
		"/setup-sheets/{id}": map[string]any{
			"get": op("Setup Sheets", "getSetupSheet", "Get a setup sheet by ID",
				"Returns one setup sheet and all of its ordered machining operations.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Setup sheet", schemaRef("SetupSheet"))}),
			"put": op("Setup Sheets", "updateSetupSheet", "Update a setup sheet",
				"Replaces or updates an existing setup sheet by ID.",
				[]map[string]any{idPath},
				jsonRequestBody("Setup sheet payload", schemaRef("SetupSheet"), true),
				map[string]any{"200": jsonResponse("Updated setup sheet", schemaRef("SetupSheet"))}),
			"delete": op("Setup Sheets", "deleteSetupSheet", "Delete a setup sheet",
				"Deletes a setup sheet by ID.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Deletion status", map[string]any{
					"type":       "object",
					"properties": map[string]any{"deleted": boolType()},
				})}),
		},
		"/setup-sheets/{id}/operations/{opId}": map[string]any{
			"post": op("Setup Sheets", "updateSetupOperation", "Update a setup sheet operation status",
				"Updates lifecycle status, linked job ID, and notes for one operation in a setup sheet.",
				[]map[string]any{
					idPath,
					pathParam("opId", "Operation identifier within the setup sheet", stringType()),
				},
				jsonRequestBody("Operation status update", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"status": map[string]any{
							"type": "string",
							"enum": []string{"pending", "in_progress", "completed", "skipped"},
						},
						"job_id": stringType(),
						"notes":  stringType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Updated setup sheet", schemaRef("SetupSheet"))}),
		},

		// ---------------------------------------------------------------------
		// Machining
		// ---------------------------------------------------------------------
		"/machining/manual/jog/stream": map[string]any{
			"get": op("Machining", "getContinuousJogStatus", "Get active continuous jog status",
				"Returns the current streaming continuous jog session state, commanded/applied velocities, and soft-limit clamp status.",
				nil, nil,
				map[string]any{"200": jsonResponse("Continuous jog status", schemaRef("ContinuousJogStatus"))}),
			"post": op("Machining", "streamContinuousJog", "Start or update streaming continuous jog",
				"Starts or updates a velocity-streamed continuous jog session (X/Y up to 1800 mm/min, Z up to 600 mm/min) with soft-limit clamping and a 300 ms heartbeat deadman watchdog. Sending zero velocities cleanly stops motion.",
				nil,
				jsonRequestBody("Continuous jog velocity command", map[string]any{
					"type":     "object",
					"required": []string{"confirmed"},
					"properties": map[string]any{
						"confirmed": boolType(),
						"vx_mm_min": numberType(),
						"vy_mm_min": numberType(),
						"vz_mm_min": numberType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Continuous jog status", schemaRef("ContinuousJogStatus"))}),
		},
		"/machining/manual/jog/stop": map[string]any{
			"post": op("Machining", "stopContinuousJog", "Stop streaming continuous jog",
				"Cleanly stops any active continuous jog session, waits for the Smoothieware planner buffer (M400) to come to rest, and releases the controller motion lock.",
				nil, nil,
				map[string]any{"200": jsonResponse("Final continuous jog status", schemaRef("ContinuousJogStatus"))}),
		},
		"/machining/manual/{action}": map[string]any{
			"post": op("Machining", "manualAction", "Execute a manual machining action",
				"Runs a manual jog, homing cycle ($H), alarm clear ($X), or EXT output toggle (ext-on / ext-off).",
				[]map[string]any{
					pathParam("action", "Manual action name", map[string]any{
						"type": "string",
						"enum": []string{"jog", "home", "clear-alarm", "ext"},
					}),
					idempotencyHeader,
				},
				jsonRequestBody("Manual action parameters", freeObject(), true),
				map[string]any{"202": jsonResponse("Accepted manual operation", schemaRef("Record"))}),
		},
		"/machining/setup": map[string]any{
			"get": op("Machining", "getMachiningSetup", "Get live machining setup state",
				"Returns current workspace revision, stock measurement, stock origin, loaded cutter, and origin-application eligibility.",
				nil, nil,
				map[string]any{"200": jsonResponse("Live machining setup state", freeObject())}),
		},
		"/machining/stock/replace": map[string]any{
			"post": op("Machining", "replaceStock", "Reset stock measurement for new stock",
				"Invalidates prior stock measurement and origin records when fresh stock is loaded.",
				nil,
				jsonRequestBody("Workspace revision", map[string]any{
					"type":       "object",
					"required":   []string{"revision"},
					"properties": map[string]any{"revision": integerType()},
				}, true),
				map[string]any{"200": jsonResponse("Updated stock state", freeObject())}),
		},
		"/machining/stock/review": map[string]any{
			"post": op("Machining", "reviewStockProbe", "Review stock probing sequence",
				"Computes a reviewed stock probing plan for the active workspace revision.",
				nil,
				jsonRequestBody("Stock probe review request", map[string]any{
					"type":     "object",
					"required": []string{"revision"},
					"properties": map[string]any{
						"revision":    integerType(),
						"y_buffer_mm": numberType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Stock probe review", freeObject())}),
		},
		"/machining/stock/probe": map[string]any{
			"post": op("Machining", "measureStock", "Execute reviewed stock probing",
				"Probes the stock datum faces using a previously reviewed stock probe ID.",
				nil,
				jsonRequestBody("Stock probe confirmation", map[string]any{
					"type":     "object",
					"required": []string{"id", "confirmed"},
					"properties": map[string]any{
						"id":        stringType(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Stock measurement record", schemaRef("Record"))}),
		},
		"/machining/stock/set-origin": map[string]any{
			"post": op("Machining", "applyStockOrigin", "Apply probed stock work origin (WCS)",
				"Writes the measured stock origin into the controller work coordinate system.",
				nil,
				jsonRequestBody("Stock origin confirmation", map[string]any{
					"type":     "object",
					"required": []string{"id", "confirmed"},
					"properties": map[string]any{
						"id":        stringType(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Applied origin record", schemaRef("Record"))}),
		},
		"/machining/cutter": map[string]any{
			"post": op("Machining", "prepareCutter", "Start guided tool change for a cutter",
				"Moves to the manual tool-change position and waits for cutter installation confirmation.",
				nil,
				jsonRequestBody("Tool change request", map[string]any{
					"type":     "object",
					"required": []string{"tool", "confirmed"},
					"properties": map[string]any{
						"tool":      integerType(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"202": jsonResponse("Accepted tool-change record", schemaRef("Record"))}),
		},
		"/machining/tools/calibrate": map[string]any{
			"post": op("Machining", "calibrateTool", "Calibrate tool length offset",
				"Runs the Carvera Air tool length calibration routine for a tool slot.",
				nil,
				jsonRequestBody("Tool calibration request", map[string]any{
					"type":     "object",
					"required": []string{"tool", "confirmed"},
					"properties": map[string]any{
						"tool":      integerType(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"202": jsonResponse("Accepted tool calibration record", schemaRef("Record"))}),
		},
		"/machining/probe-tool": map[string]any{
			"post": op("Machining", "loadProbeTool", "Load 3D touch probe (T999990)",
				"Starts the guided tool change sequence to load the Carvera Air 3D touch probe (tool 999990).",
				nil,
				jsonRequestBody("Probe load confirmation", map[string]any{
					"type":       "object",
					"required":   []string{"confirmed"},
					"properties": map[string]any{"confirmed": boolType()},
				}, true),
				map[string]any{"202": jsonResponse("Accepted probe load record", schemaRef("Record"))}),
		},
		"/machining/cutter/continue": map[string]any{
			"post": op("Machining", "confirmCutter", "Confirm cutter installation and resume",
				"Confirms manual cutter swap during an active tool change and completes tool length measurement.",
				nil,
				jsonRequestBody("Cutter swap confirmation", map[string]any{
					"type":       "object",
					"required":   []string{"confirmed"},
					"properties": map[string]any{"confirmed": boolType()},
				}, true),
				map[string]any{"200": jsonResponse("Tool change completion record", schemaRef("Record"))}),
		},
		"/machining/probe-routines/review": map[string]any{
			"post": op("Machining", "reviewGeneralProbe", "Review a general probing routine",
				"Validates a general probing routine (z_surface, edge_x, edge_y, corner_xy, bore_center, boss_center, pocket_width, web_width) and generates a review ID.",
				nil,
				jsonRequestBody("General probe specification", freeObject(), true),
				map[string]any{"200": jsonResponse("Reviewed general probe plan", freeObject())}),
		},
		"/machining/probe-routines/run": map[string]any{
			"post": op("Machining", "runGeneralProbe", "Execute a reviewed general probing routine",
				"Runs a previously reviewed general probing routine after confirmation.",
				nil,
				jsonRequestBody("General probe execution confirmation", map[string]any{
					"type":     "object",
					"required": []string{"review_id", "confirmed"},
					"properties": map[string]any{
						"review_id": stringType(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"202": jsonResponse("Accepted probing operation", schemaRef("Record"))}),
		},
		"/machining/overrides/feed": map[string]any{
			"post": op("Machining", "setFeedOverride", "Set live feed-rate override percentage",
				"Adjusts the live feed-rate override on the Carvera controller.",
				nil,
				jsonRequestBody("Feed override percentage", map[string]any{
					"type":       "object",
					"required":   []string{"percent"},
					"properties": map[string]any{"percent": integerType()},
				}, true),
				map[string]any{"200": jsonResponse("Applied feed override", freeObject())}),
		},
		"/machining/overrides/spindle": map[string]any{
			"post": op("Machining", "setSpindleOverride", "Set live spindle-speed override percentage",
				"Adjusts the live spindle RPM override on the Carvera controller.",
				nil,
				jsonRequestBody("Spindle override percentage", map[string]any{
					"type":       "object",
					"required":   []string{"percent"},
					"properties": map[string]any{"percent": integerType()},
				}, true),
				map[string]any{"200": jsonResponse("Applied spindle override", freeObject())}),
		},
		"/machining/mdi": map[string]any{
			"post": op("Machining", "runMDI", "Execute a controlled MDI G-code command",
				"Validates and executes a single allowlisted manual data input (MDI) command against machining safety checks.",
				nil,
				jsonRequestBody("Controlled MDI request", map[string]any{
					"type":     "object",
					"required": []string{"command"},
					"properties": map[string]any{
						"command":       stringType(),
						"confirmed":     boolType(),
						"allow_spindle": boolType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("MDI execution result", freeObject())}),
		},
		"/machining/audio/status": map[string]any{
			"get": op("Machining", "getAudioStatus", "Get daemon acoustic chatter FFT monitor status",
				"Returns the current daemon-side audio capture state, active input source, tooth-passing frequency, live chatter index, peak chatter frequency, auto-nudge count, and detected audio devices.",
				nil, nil,
				map[string]any{"200": jsonResponse("Acoustic chatter monitor status", schemaRef("AudioStatus"))}),
		},
		"/machining/audio/devices": map[string]any{
			"get": op("Machining", "listAudioDevices", "List available daemon audio input devices",
				"Enumerates local host audio capture devices (AVFoundation on macOS, ALSA on Linux) plus any CLI-configured WAV audio input.",
				nil, nil,
				map[string]any{"200": jsonResponse("Detected audio input devices", arrayOf(schemaRef("AudioDevice")))}),
		},
		"/machining/audio/start": map[string]any{
			"post": op("Machining", "startAudioMonitor", "Start daemon-side acoustic chatter FFT capture",
				"Starts pure-Go 2048-point FFT chatter monitoring on a local capture device or CLI-configured WAV input. File inputs not configured on the daemon command line are rejected.",
				nil,
				jsonRequestBody("Optional audio capture configuration", schemaRef("AudioConfig"), false),
				map[string]any{"200": jsonResponse("Updated acoustic chatter monitor status", schemaRef("AudioStatus"))}),
		},
		"/machining/audio/stop": map[string]any{
			"post": op("Machining", "stopAudioMonitor", "Stop daemon-side acoustic chatter FFT capture",
				"Stops active daemon-side audio capture and resets live chatter metrics.",
				nil, nil,
				map[string]any{"200": jsonResponse("Stopped acoustic chatter monitor status", schemaRef("AudioStatus"))}),
		},
		"/machining/audio/config": map[string]any{
			"put": op("Machining", "updateAudioConfig", "Update acoustic chatter FFT monitor configuration",
				"Updates fallback spindle RPM, flute count, M220 auto-nudge enablement, and chatter threshold settings.",
				nil,
				jsonRequestBody("Audio chatter configuration", schemaRef("AudioConfig"), true),
				map[string]any{"200": jsonResponse("Updated acoustic chatter monitor status", schemaRef("AudioStatus"))}),
		},
		"/machining/audio/stream": map[string]any{
			"get": op("Machining", "streamAudioFFT", "Stream real-time daemon acoustic FFT frames over SSE",
				"Emits an initial audio_status event followed by real-time audio_fft spectrum and chatter frames over text/event-stream.",
				nil, nil,
				map[string]any{
					"200": map[string]any{
						"description": "Server-sent audio FFT stream (audio_status and audio_fft events)",
						"content": map[string]any{
							"text/event-stream": map[string]any{
								"schema": stringType(),
							},
						},
					},
				}),
		},
		"/machining/jobs/{id}/review": map[string]any{
			"post": op("Machining", "reviewJob", "Review a prepared job before live start",
				"Verifies loaded tool, stock origin, preflight bounds, and workspace revision for a prepared job.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Job review summary", freeObject())}),
		},
		"/machining/jobs/{id}/start": map[string]any{
			"post": op("Machining", "startReviewedJob", "Start a reviewed live machining job",
				"Starts execution of a previously reviewed job after confirmation.",
				[]map[string]any{idPath, idempotencyHeader},
				jsonRequestBody("Reviewed job start confirmation", map[string]any{
					"type":     "object",
					"required": []string{"review_id", "confirmed"},
					"properties": map[string]any{
						"review_id": stringType(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"202": jsonResponse("Accepted job start record", schemaRef("Record"))}),
		},
		"/machining/jobs/{id}/restart-plan": map[string]any{
			"post": op("Machining", "planJobRestart", "Build a restart-from-line plan for a stored job",
				"Downloads the job's G-code program from controller storage and synthesizes a modal-state header and safe Z-clearance lead-in to resume from target_line.",
				[]map[string]any{idPath},
				jsonRequestBody("Restart-from-line parameters", map[string]any{
					"type":     "object",
					"required": []string{"target_line"},
					"properties": map[string]any{
						"target_line":        integerType(),
						"clearance_z_mm":     numberType(),
						"plunge_feed_mm_min": numberType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Restart-from-line plan", schemaRef("RestartPlan"))}),
		},
		"/machining/restart/plan": map[string]any{
			"post": op("Machining", "planProgramRestart", "Build a restart-from-line plan for raw G-code",
				"Reconstructs modal state, tool, spindle, and safe Z lead-in for resuming raw G-code from target_line.",
				nil,
				jsonRequestBody("Raw restart plan request", map[string]any{
					"type":     "object",
					"required": []string{"program", "target_line"},
					"properties": map[string]any{
						"program":            stringType(),
						"target_line":        integerType(),
						"clearance_z_mm":     numberType(),
						"plunge_feed_mm_min": numberType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Restart-from-line plan", schemaRef("RestartPlan"))}),
		},
		"/machining/restart/prepare": map[string]any{
			"post": op("Machining", "prepareProgramRestart", "Build and upload a restart-from-line job",
				"Synthesizes a restart-from-line G-code program and uploads it as a prepared machining job.",
				[]map[string]any{idempotencyHeader},
				jsonRequestBody("Restart job preparation request", map[string]any{
					"type":     "object",
					"required": []string{"program", "target_line"},
					"properties": map[string]any{
						"name":               stringType(),
						"program":            stringType(),
						"target_line":        integerType(),
						"clearance_z_mm":     numberType(),
						"plunge_feed_mm_min": numberType(),
					},
				}, true),
				map[string]any{"202": jsonResponse("Prepared restart plan and job operation", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"plan":      schemaRef("RestartPlan"),
						"operation": schemaRef("Record"),
					},
				})}),
		},

		// ---------------------------------------------------------------------
		// Vacuum & Telemetry
		// ---------------------------------------------------------------------
		"/vacuum": map[string]any{
			"get": op("Vacuum & Telemetry", "getVacuumStatus", "Get native EXT SSR vacuum status and policy",
				"Returns current EXT output state and saved automatic vacuum pre-roll/post-roll policy.",
				nil, nil,
				map[string]any{"200": jsonResponse("Vacuum status and policy", freeObject())}),
		},
		"/vacuum/policy": map[string]any{
			"put": op("Vacuum & Telemetry", "setVacuumPolicy", "Update native EXT SSR vacuum policy",
				"Configures automatic vacuum switching around machining jobs (pre-roll, post-roll, pause behavior).",
				nil,
				jsonRequestBody("Vacuum policy payload", schemaRef("VacuumPolicy"), true),
				map[string]any{"200": jsonResponse("Saved vacuum policy", schemaRef("VacuumPolicy"))}),
		},
		"/vacuum/ext": map[string]any{
			"post": op("Vacuum & Telemetry", "setVacuumEXT", "Toggle native EXT SSR output live",
				"Directly enables (M851 S100) or disables (M852) the Carvera Air EXT solid-state relay output.",
				nil,
				jsonRequestBody("EXT toggle request", map[string]any{
					"type":       "object",
					"required":   []string{"enabled"},
					"properties": map[string]any{"enabled": boolType()},
				}, true),
				map[string]any{"200": jsonResponse("Updated EXT vacuum state", freeObject())}),
		},
		"/telemetry": map[string]any{
			"get": op("Vacuum & Telemetry", "getTelemetry", "Get live telemetry samples, alerts, and watchdog policy",
				"Returns up to 1,800 recent telemetry samples from the in-memory ring buffer along with watchdog alerts and active watchdog policy.",
				[]map[string]any{queryParam("limit", "Number of recent samples to return (default 300, maximum 1800)", false, integerType())},
				nil,
				map[string]any{"200": jsonResponse("Telemetry bundle", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"samples":  arrayOf(schemaRef("TelemetrySample")),
						"alerts":   arrayOf(freeObject()),
						"watchdog": schemaRef("WatchdogPolicy"),
					},
				})}),
		},
		"/telemetry/watchdog": map[string]any{
			"put": op("Vacuum & Telemetry", "setWatchdogPolicy", "Update spindle stall and overtemperature watchdog policy",
				"Configures RPM droop percentage, minimum target RPM, consecutive sample count, maximum spindle temperature, and response action (alert, feed_drop_50, or hold).",
				nil,
				jsonRequestBody("Watchdog policy payload", schemaRef("WatchdogPolicy"), true),
				map[string]any{"200": jsonResponse("Saved watchdog policy", schemaRef("WatchdogPolicy"))}),
		},
		"/telemetry/recordings": map[string]any{
			"get": op("Vacuum & Telemetry", "listFlightRecordings", "List per-job telemetry flight recordings",
				"Returns persisted telemetry flight recordings collected during machining jobs.",
				nil, nil,
				map[string]any{"200": jsonResponse("Flight recordings", arrayOf(schemaRef("FlightRecording")))}),
		},
		"/telemetry/recordings/{jobId}": map[string]any{
			"get": op("Vacuum & Telemetry", "getFlightRecording", "Get a job flight recording",
				"Returns summary metrics, watchdog alerts, and up to 1,800 evenly decimated telemetry samples for a job.",
				[]map[string]any{pathParam("jobId", "Machining job identifier", stringType())},
				nil,
				map[string]any{"200": jsonResponse("Flight recording", schemaRef("FlightRecording"))}),
		},

		// ---------------------------------------------------------------------
		// Metrology
		// ---------------------------------------------------------------------
		"/metrology/probe-calibration": map[string]any{
			"get": op("Metrology", "getProbeCalibration", "Get active 3D touch probe calibration",
				"Returns the persisted stylus ball diameter and XY runout calibration for the 3D touch probe.",
				nil, nil,
				map[string]any{"200": jsonResponse("Probe calibration", schemaRef("ProbeCalibration"))}),
		},
		"/metrology/probe-calibration/run": map[string]any{
			"post": op("Metrology", "runProbeCalibration", "Run 3D touch probe stylus calibration",
				"Probes a reference ring gauge or gauge block to calibrate effective stylus ball diameter and XY runout.",
				nil,
				jsonRequestBody("Probe calibration execution request", map[string]any{
					"type":     "object",
					"required": []string{"spec", "confirmed"},
					"properties": map[string]any{
						"spec":      freeObject(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Measured probe calibration", schemaRef("ProbeCalibration"))}),
		},
		"/metrology/stock-angle": map[string]any{
			"post": op("Metrology", "probeStockAngle", "Probe stock skew angle",
				"Takes two edge probe touches along a stock face and computes the XY skew angle in degrees.",
				nil,
				jsonRequestBody("Stock angle probing request", map[string]any{
					"type":     "object",
					"required": []string{"spec", "confirmed"},
					"properties": map[string]any{
						"spec":      freeObject(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Measured stock angle", freeObject())}),
		},
		"/metrology/fai": map[string]any{
			"get": op("Metrology", "listFAIReports", "List first-article inspection (FAI) reports",
				"Returns all persisted first-article inspection reports ordered newest first.",
				nil, nil,
				map[string]any{"200": jsonResponse("FAI reports", arrayOf(schemaRef("FAIReport")))}),
		},
		"/metrology/fai/plans": map[string]any{
			"get": op("Metrology", "listFAIPlans", "List staged first-article inspection (FAI) plans",
				"Returns all staged CAD-derived and custom first-article inspection plans ordered newest first.",
				nil, nil,
				map[string]any{"200": jsonResponse("Staged FAI plans", arrayOf(freeObject()))}),
			"post": op("Metrology", "saveFAIPlan", "Save or update a staged FAI plan",
				"Persists a staged CAD-derived or custom first-article inspection plan so it can be reviewed and run in Inspect & ops.",
				nil,
				jsonRequestBody("FAI plan definition", freeObject(), true),
				map[string]any{"200": jsonResponse("Saved FAI plan", freeObject())}),
		},
		"/metrology/fai/plans/{id}": map[string]any{
			"get": op("Metrology", "getFAIPlan", "Get a staged FAI plan",
				"Returns a single staged first-article inspection plan by ID.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Staged FAI plan", freeObject())}),
			"delete": op("Metrology", "deleteFAIPlan", "Delete a staged FAI plan",
				"Deletes a staged first-article inspection plan by ID.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Deletion status", freeObject())}),
		},
		"/metrology/fai/plans/{id}/run": map[string]any{
			"post": op("Metrology", "runSavedFAIPlan", "Execute a staged FAI plan by ID",
				"Loads a staged first-article inspection plan by ID, probes each feature on the machine, and persists an FAIReport.",
				[]map[string]any{idPath},
				jsonRequestBody("Staged FAI run confirmation", map[string]any{
					"type":       "object",
					"required":   []string{"confirmed"},
					"properties": map[string]any{"confirmed": boolType()},
				}, true),
				map[string]any{"200": jsonResponse("Completed FAI report", schemaRef("FAIReport"))}),
		},
		"/metrology/fai/{id}": map[string]any{
			"get": op("Metrology", "getFAIReport", "Get a first-article inspection report",
				"Returns feature-by-feature pass/fail measurements and suggested radial compensation for one FAI run.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("FAI report", schemaRef("FAIReport"))}),
		},
		"/metrology/fai/run": map[string]any{
			"post": op("Metrology", "runFAIPlan", "Execute a first-article inspection (FAI) plan",
				"Probes up to 64 features on a machined part, checks nominal +/- tolerance limits, and persists an FAIReport.",
				nil,
				jsonRequestBody("FAI execution request", map[string]any{
					"type":     "object",
					"required": []string{"plan", "confirmed"},
					"properties": map[string]any{
						"plan":      freeObject(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Completed FAI report", schemaRef("FAIReport"))}),
		},
		"/metrology/surface-maps": map[string]any{
			"get": op("Metrology", "listSurfaceMaps", "List Z auto-leveling surface maps",
				"Returns persisted Z height maps ordered newest first.",
				nil, nil,
				map[string]any{"200": jsonResponse("Surface maps", arrayOf(schemaRef("SurfaceMap")))}),
		},
		"/metrology/surface-maps/{id}": map[string]any{
			"get": op("Metrology", "getSurfaceMap", "Get a Z auto-leveling surface map",
				"Returns grid coordinates and probed Z heights for one surface map.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Surface map", schemaRef("SurfaceMap"))}),
		},
		"/metrology/surface-maps/review": map[string]any{
			"post": op("Metrology", "reviewSurfaceMap", "Review a Z auto-leveling grid probe plan",
				"Validates grid spacing, bounds, and clearance for a Z auto-leveling surface map.",
				nil,
				jsonRequestBody("Surface map probe specification", freeObject(), true),
				map[string]any{"200": jsonResponse("Reviewed surface map plan", freeObject())}),
		},
		"/metrology/surface-maps/run": map[string]any{
			"post": op("Metrology", "runSurfaceMap", "Execute a reviewed Z auto-leveling surface map probe",
				"Probes the grid points and saves the measured surface map.",
				nil,
				jsonRequestBody("Surface map execution confirmation", map[string]any{
					"type":     "object",
					"required": []string{"review_id", "confirmed"},
					"properties": map[string]any{
						"review_id": stringType(),
						"confirmed": boolType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Measured surface map", schemaRef("SurfaceMap"))}),
		},
		"/metrology/surface-maps/{id}/warp": map[string]any{
			"post": op("Metrology", "warpGCodeWithSurfaceMap", "Warp G-code Z heights using a surface map",
				"Subdivides XY cutting moves and bilinearly interpolates Z offsets from a saved surface map.",
				[]map[string]any{idPath},
				jsonRequestBody("G-code warp request", map[string]any{
					"type":     "object",
					"required": []string{"program"},
					"properties": map[string]any{
						"program":        stringType(),
						"max_segment_mm": numberType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Warped G-code and interpolation report", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"program": stringType(),
						"report":  freeObject(),
					},
				})}),
		},
		"/gcode/rotate": map[string]any{
			"post": op("Metrology", "rotateGCodeXY", "Rotate G-code XY coordinates to match stock skew angle",
				"Transforms XY linear and G17 arc coordinates (including I/J centers) around an origin by angle_degrees while leaving G53 machine moves untouched.",
				nil,
				jsonRequestBody("XY G-code rotation request", map[string]any{
					"type":     "object",
					"required": []string{"gcode", "angle_degrees"},
					"properties": map[string]any{
						"gcode":         stringType(),
						"program":       stringType(),
						"origin_x":      numberType(),
						"origin_y":      numberType(),
						"angle_degrees": numberType(),
					},
				}, true),
				map[string]any{"200": jsonResponse("Rotated G-code program and summary", schemaRef("RotateGCodeResult"))}),
		},

		// ---------------------------------------------------------------------
		// CamCraft Integration Export
		// ---------------------------------------------------------------------
		"/camcraft/export": map[string]any{
			"get": op("CamCraft", "exportCamCraftContext", "Export CamCraft machine, tool, and fixture context",
				"Returns a structured CamCraftContext JSON summary linking Carvera Air kinematics, active workspace stock/workholding, tool library, and download URLs.",
				nil, nil,
				map[string]any{"200": jsonResponse("CamCraft integration context", schemaRef("CamCraftContext"))}),
		},
		"/camcraft/machine.mch": map[string]any{
			"get": op("CamCraft", "exportCamCraftMachine", "Export Carvera Air machine definition (.mch)",
				"Exports Carvera Air travel limits, spindle speed range, tool changer configuration, and controller kinematics in CamCraft .mch format.",
				nil, nil,
				map[string]any{"200": jsonResponse("CamCraft machine definition", freeObject())}),
		},
		"/camcraft/tools.camtools": map[string]any{
			"get": op("CamCraft", "exportCamCraftTools", "Export CNCdeck tool library (.camtools)",
				"Exports the CNCdeck tool library (including endmills, ballnose, drills, chamfers, and threadmills) in CamCraft .camtools format.",
				nil, nil,
				map[string]any{"200": jsonResponse("CamCraft tool library export", freeObject())}),
		},
		"/camcraft/fixtures.stl": map[string]any{
			"get": op("CamCraft", "exportCamCraftFixturesSTL", "Export active workspace fixtures as binary STL",
				"Merges active workspace vise, clamp, and fixture meshes in plate coordinates and streams binary STL geometry for CamCraft collision avoidance.",
				nil, nil,
				map[string]any{
					"200": map[string]any{
						"description": "Binary STL mesh of active fixtures",
						"content": map[string]any{
							"model/stl":                map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
							"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						},
					},
				}),
		},

		// ---------------------------------------------------------------------
		// Vision & Camera
		// ---------------------------------------------------------------------
		"/vision/checkpoints": map[string]any{
			"get": op("Vision & Camera", "listVisualCheckpoints", "List captured visual checkpoints",
				"Returns visual checkpoint metadata ordered newest first, optionally filtered by job_id and limited by limit.",
				[]map[string]any{
					queryParam("job_id", "Optional job ID filter", false, stringType()),
					queryParam("limit", "Optional maximum checkpoints to return", false, integerType()),
				},
				nil,
				map[string]any{"200": jsonResponse("Visual checkpoints", arrayOf(schemaRef("VisualCheckpoint")))}),
			"post": op("Vision & Camera", "createVisualCheckpoint", "Capture a visual checkpoint from the configured camera",
				"Fetches a JPEG, PNG, or WebP frame from the server-configured camera URL (5-second timeout, 10 MiB max), persists image bytes and SQLite metadata, and publishes a vision_checkpoint SSE event.",
				nil,
				jsonRequestBody("Visual checkpoint capture metadata", schemaRef("CaptureCheckpointRequest"), false),
				map[string]any{"201": jsonResponse("Captured visual checkpoint", schemaRef("VisualCheckpoint"))}),
		},
		"/vision/checkpoints/capture": map[string]any{
			"post": op("Vision & Camera", "captureVisualCheckpoint", "Capture a visual checkpoint from the configured camera",
				"Fetches a JPEG, PNG, or WebP frame from the configured camera URL (5-second timeout, 10 MiB max), snapshots machine status, persists image bytes and SQLite metadata, and publishes a vision_checkpoint SSE event.",
				nil,
				jsonRequestBody("Visual checkpoint capture metadata", schemaRef("CaptureCheckpointRequest"), false),
				map[string]any{"201": jsonResponse("Captured visual checkpoint", schemaRef("VisualCheckpoint"))}),
		},
		"/vision/checkpoints/{id}": map[string]any{
			"get": op("Vision & Camera", "getVisualCheckpoint", "Get visual checkpoint metadata",
				"Returns metadata for a single visual checkpoint by its 32-hex ID.",
				[]map[string]any{idPath}, nil,
				map[string]any{"200": jsonResponse("Visual checkpoint metadata", schemaRef("VisualCheckpoint"))}),
		},
		"/vision/checkpoints/{id}/image": map[string]any{
			"get": op("Vision & Camera", "getVisualCheckpointImage", "Download visual checkpoint image bytes",
				"Returns the raw JPEG, PNG, or WebP image bytes for a visual checkpoint.",
				[]map[string]any{idPath}, nil,
				map[string]any{
					"200": map[string]any{
						"description": "Stored checkpoint image",
						"content": map[string]any{
							"image/jpeg": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
							"image/png":  map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
							"image/webp": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						},
					},
				}),
		},
		"/camera/status": map[string]any{
			"get": op("Vision & Camera", "getCameraStatus", "Check camera snapshot and stream status",
				"Reports whether a camera source is configured on the CNCdeck daemon and live MJPEG hub status.",
				nil, nil,
				map[string]any{"200": jsonResponse("Camera configuration and stream status", map[string]any{
					"type": "object",
					"properties": map[string]any{
						"configured":          boolType(),
						"streaming_supported": boolType(),
						"backend":             stringType(),
						"stream_url":          stringType(),
						"stream_capturing":    boolType(),
						"stream_subscribers":  integerType(),
						"stream_fps":          numberType(),
						"stream_frame_count":  integerType(),
					},
				})}),
		},
		"/camera/snapshot": map[string]any{
			"get": op("Vision & Camera", "getCameraSnapshot", "Proxy a live camera snapshot",
				"Fetches and streams a live JPEG, PNG, or WebP frame from the configured camera URL or active single-owner camera hub.",
				nil, nil,
				map[string]any{
					"200": map[string]any{
						"description": "Live camera snapshot image",
						"content": map[string]any{
							"image/jpeg": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
							"image/png":  map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
							"image/webp": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						},
					},
				}),
		},
		"/camera/stream": map[string]any{
			"get": op("Vision & Camera", "getCameraStream", "Stream live MJPEG video from the single-owner camera hub",
				"Streams multipart/x-mixed-replace JPEG frames from the daemon's single-owner camera hub without contending with flight MP4 recording or snapshots.",
				[]map[string]any{
					{
						"name":        "fps",
						"in":          "query",
						"required":    false,
						"description": "Target maximum frames per second (1 to 30, default 15).",
						"schema":      integerType(),
					},
				}, nil,
				map[string]any{
					"200": map[string]any{
						"description": "Live multipart/x-mixed-replace MJPEG frame stream",
						"content": map[string]any{
							"multipart/x-mixed-replace": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						},
					},
				}),
		},

		// ---------------------------------------------------------------------
		// Streamable HTTP MCP
		// ---------------------------------------------------------------------
		"/mcp": map[string]any{
			"post": op("MCP", "handleMCP", "Streamable HTTP MCP JSON-RPC 2.0 endpoint",
				"Accepts JSON-RPC 2.0 Model Context Protocol requests (initialize, tools/list, tools/call, resources/list, resources/read) for agent control of CNCdeck.",
				nil,
				jsonRequestBody("JSON-RPC 2.0 MCP request", schemaRef("JSONRPCRequest"), true),
				map[string]any{
					"200": jsonResponse("JSON-RPC 2.0 MCP response", schemaRef("JSONRPCResponse")),
					"202": map[string]any{"description": "Accepted JSON-RPC notification (no response body)"},
				}),
		},
	}
}

func buildSchemas() map[string]any {
	return map[string]any{
		"ErrorResponse": map[string]any{
			"type":     "object",
			"required": []string{"error"},
			"properties": map[string]any{
				"error":  stringType(),
				"result": map[string]any{"description": "Optional partial result alongside the error"},
			},
		},
		"Status": map[string]any{
			"type":     "object",
			"required": []string{"connected", "generation", "stale", "target", "capability", "protocol", "motion_enabled", "autonomy"},
			"properties": map[string]any{
				"released_for_jog": boolType(),
				"connected":        boolType(),
				"generation":       integerType(),
				"last_observed_at": map[string]any{"type": []string{"string", "null"}, "format": "date-time"},
				"stale":            boolType(),
				"report":           map[string]any{"type": []string{"object", "null"}, "additionalProperties": true},
				"target":           stringType(),
				"capability":       stringType(),
				"protocol":         map[string]any{"type": "string", "enum": []string{"framed", "legacy"}},
				"motion_enabled":   boolType(),
				"autonomy": map[string]any{
					"type": "string",
					"enum": []string{"observe", "propose", "supervised_probe", "supervised_run", "autonomous"},
				},
				"storage_error":  stringType(),
				"identity_error": stringType(),
			},
		},
		"Record": map[string]any{
			"type":     "object",
			"required": []string{"id", "kind", "target", "state", "observations", "created_at", "updated_at"},
			"properties": map[string]any{
				"id":               stringType(),
				"kind":             stringType(),
				"target":           stringType(),
				"state":            stringType(),
				"requested_action": stringType(),
				"job_id":           stringType(),
				"file":             stringType(),
				"name":             stringType(),
				"required_tools":   arrayOf(integerType()),
				"sha256":           stringType(),
				"error":            stringType(),
				"result":           map[string]any{"description": "Kind-specific JSON payload"},
				"observations": arrayOf(map[string]any{
					"type":     "object",
					"required": []string{"at", "state"},
					"properties": map[string]any{
						"at":     map[string]any{"type": "string", "format": "date-time"},
						"state":  stringType(),
						"detail": stringType(),
					},
				}),
				"created_at": map[string]any{"type": "string", "format": "date-time"},
				"updated_at": map[string]any{"type": "string", "format": "date-time"},
			},
		},
		"ToolDefinition": map[string]any{
			"type":        "object",
			"description": "Physical cutter or probe stored in the CNCdeck tool library.",
			"required":    []string{"number", "name", "kind", "diameter_mm", "stickout_mm"},
			"properties": map[string]any{
				"number": map[string]any{
					"type":        "integer",
					"description": "Tool slot number: 0 (wired Z probe), 1–99 (cutters), or 999990 (3D touch probe)",
				},
				"name": stringType(),
				"kind": map[string]any{
					"type": "string",
					"enum": []string{
						"endmill", "ballnose", "chamfer", "drill", "facemill",
						"vbit", "engraver", "threadmill", "probe_3d", "probe_z",
					},
				},
				"diameter_mm":          numberType(),
				"flute_length_mm":      numberType(),
				"stickout_mm":          numberType(),
				"flutes":               integerType(),
				"corner_radius_mm":     numberType(),
				"holder_diameter_mm":   numberType(),
				"holder_length_mm":     numberType(),
				"material":             map[string]any{"type": "string", "enum": []string{"", "carbide", "hss", "diamond", "steel", "ceramic"}},
				"notes":                stringType(),
				"last_measured_tlo_mm": map[string]any{"type": []string{"number", "null"}},
				"last_calibrated_at":   map[string]any{"type": []string{"string", "null"}, "format": "date-time"},
				"usage_seconds":        numberType(),
				"job_count":            integerType(),
				"updated_at":           map[string]any{"type": "string", "format": "date-time"},
			},
		},
		"ContinuousJogStatus": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"active":             boolType(),
				"session_id":         stringType(),
				"commanded_mm_min":   arrayOf(numberType()),
				"applied_mm_min":     arrayOf(numberType()),
				"feed_mm_min":        numberType(),
				"target_position_mm": arrayOf(numberType()),
				"clamped_axes":       arrayOf(stringType()),
				"segments_sent":      integerType(),
				"stop_reason":        stringType(),
			},
		},
		"ToolImportResult": map[string]any{
			"type":        "object",
			"description": "Result or dry-run preview of a bulk tool library import.",
			"required":    []string{"format", "mode", "numbering", "dry_run", "imported", "created", "updated", "skipped", "deleted", "tools"},
			"properties": map[string]any{
				"format":    stringType(),
				"mode":      map[string]any{"type": "string", "enum": []string{"merge", "replace", "skip_existing"}},
				"numbering": map[string]any{"type": "string", "enum": []string{"preserve", "by_kind", "sequential"}},
				"dry_run":   boolType(),
				"imported":  integerType(),
				"created":   integerType(),
				"updated":   integerType(),
				"skipped":   integerType(),
				"deleted":   integerType(),
				"warnings":  arrayOf(stringType()),
				"tools":     arrayOf(schemaRef("ToolDefinition")),
			},
		},
		"AutonomyPolicy": map[string]any{
			"type":        "object",
			"description": "Persisted 5-level agent autonomy settings for a machine target.",
			"required":    []string{"level", "max_agent_jog_mm", "allow_feed_override", "allow_mdi"},
			"properties": map[string]any{
				"level": map[string]any{
					"type": "string",
					"enum": []string{"observe", "propose", "supervised_probe", "supervised_run", "autonomous"},
				},
				"max_agent_jog_mm":    numberType(),
				"allow_feed_override": boolType(),
				"allow_mdi":           boolType(),
				"updated_at":          map[string]any{"type": "string", "format": "date-time"},
				"updated_by":          stringType(),
			},
		},
		"PolicyDecision": map[string]any{
			"type":     "object",
			"required": []string{"allowed", "requires_approval", "level", "action"},
			"properties": map[string]any{
				"allowed":           boolType(),
				"requires_approval": boolType(),
				"level":             stringType(),
				"action":            stringType(),
				"code":              stringType(),
				"reason":            stringType(),
			},
		},
		"Proposal": map[string]any{
			"type":        "object",
			"description": "Agent-submitted machine action awaiting or decided by human operator approval.",
			"required":    []string{"id", "state", "actor", "action", "kind", "title", "summary", "created_at", "expires_at"},
			"properties": map[string]any{
				"id": stringType(),
				"state": map[string]any{
					"type": "string",
					"enum": []string{"pending", "approved", "rejected", "expired", "executing", "completed", "failed"},
				},
				"actor": stringType(),
				"action": map[string]any{
					"type": "string",
					"enum": []string{"read", "plan", "upload", "manual_move", "probe", "set_wcs", "tool_change", "job_start", "override", "mdi", "firmware"},
				},
				"kind":                stringType(),
				"title":               stringType(),
				"summary":             stringType(),
				"payload":             freeObject(),
				"review_summary":      freeObject(),
				"created_at":          map[string]any{"type": "string", "format": "date-time"},
				"expires_at":          map[string]any{"type": "string", "format": "date-time"},
				"decided_at":          map[string]any{"type": []string{"string", "null"}, "format": "date-time"},
				"decided_by":          stringType(),
				"decision_note":       stringType(),
				"execution_record_id": stringType(),
				"error":               stringType(),
			},
		},
		"ProposalRequest": map[string]any{
			"type":     "object",
			"required": []string{"actor", "action", "kind", "title", "summary"},
			"properties": map[string]any{
				"actor":          stringType(),
				"action":         stringType(),
				"kind":           stringType(),
				"title":          stringType(),
				"summary":        stringType(),
				"payload":        freeObject(),
				"review_summary": freeObject(),
				"ttl":            integerType(),
			},
		},
		"SetupSheet": map[string]any{
			"type":     "object",
			"required": []string{"id", "name", "operations"},
			"properties": map[string]any{
				"id":          stringType(),
				"name":        stringType(),
				"part_number": stringType(),
				"material":    stringType(),
				"notes":       stringType(),
				"operations": arrayOf(map[string]any{
					"type":     "object",
					"required": []string{"id", "order", "name", "wcs", "status"},
					"properties": map[string]any{
						"id":             stringType(),
						"order":          integerType(),
						"name":           stringType(),
						"workholding":    stringType(),
						"wcs":            map[string]any{"type": "string", "enum": []string{"G54", "G55", "G56", "G57", "G58", "G59"}},
						"stock_size_mm":  arrayOf(numberType()),
						"required_tools": arrayOf(integerType()),
						"probe_notes":    stringType(),
						"job_id":         stringType(),
						"program_name":   stringType(),
						"program_sha256": stringType(),
						"status":         map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed", "skipped"}},
						"notes":          stringType(),
						"completed_at":   map[string]any{"type": []string{"string", "null"}, "format": "date-time"},
					},
				}),
				"created_at": map[string]any{"type": "string", "format": "date-time"},
				"updated_at": map[string]any{"type": "string", "format": "date-time"},
			},
		},
		"CutSimResult": map[string]any{
			"type":        "object",
			"description": "Result of 3D dexel material removal simulation, engagement metrics, physics warnings, and optional CAD diff.",
			"required": []string{
				"sha256", "material", "resolution_mm", "initial_volume_mm3", "removed_volume_mm3",
				"removed_percent", "peak_mrr_mm3_per_sec", "peak_depth_mm", "peak_chip_load_mm",
				"estimated_seconds", "grid", "move_stats", "warnings",
			},
			"properties": map[string]any{
				"sha256":               stringType(),
				"material":             stringType(),
				"resolution_mm":        numberType(),
				"initial_volume_mm3":   numberType(),
				"removed_volume_mm3":   numberType(),
				"removed_percent":      numberType(),
				"peak_mrr_mm3_per_sec": numberType(),
				"peak_depth_mm":        numberType(),
				"peak_chip_load_mm":    numberType(),
				"estimated_seconds":    numberType(),
				"grid": map[string]any{
					"type":     "object",
					"required": []string{"nx", "ny", "stock_size_mm", "stock_pose", "dx_mm", "dy_mm", "heights_mm"},
					"properties": map[string]any{
						"nx":            integerType(),
						"ny":            integerType(),
						"stock_size_mm": arrayOf(numberType()),
						"stock_pose":    freeObject(),
						"dx_mm":         numberType(),
						"dy_mm":         numberType(),
						"heights_mm":    arrayOf(numberType()),
					},
				},
				"move_stats":           arrayOf(freeObject()),
				"move_stats_truncated": boolType(),
				"warnings":             arrayOf(freeObject()),
				"warnings_truncated":   boolType(),
				"snapshots":            arrayOf(freeObject()),
				"cad_diff":             map[string]any{"type": []string{"object", "null"}, "additionalProperties": true},
			},
		},
		"FeedOptimizeResult": map[string]any{
			"type":        "object",
			"description": "Result of dexel engagement-based G-code feed-rate optimization for the Carvera Air 200 W spindle.",
			"required":    []string{"program", "material", "original_estimated_seconds", "optimized_estimated_seconds", "adjusted_moves"},
			"properties": map[string]any{
				"program":                     stringType(),
				"material":                    stringType(),
				"original_estimated_seconds":  numberType(),
				"optimized_estimated_seconds": numberType(),
				"time_saved_seconds":          numberType(),
				"adjusted_moves":              integerType(),
				"throttled_moves":             integerType(),
				"accelerated_moves":           integerType(),
				"target_mrr_mm3_per_sec":      numberType(),
				"peak_mrr_before_mm3_per_sec": numberType(),
				"peak_mrr_after_mm3_per_sec":  numberType(),
				"min_feed_scale":              numberType(),
				"max_feed_scale":              numberType(),
				"warnings":                    arrayOf(freeObject()),
			},
		},
		"MultiOpSimResult": map[string]any{
			"type":        "object",
			"description": "Result of multi-operation simulation carrying in-process stock (IPS) across flipped or rotated setups.",
			"required":    []string{"operations", "total_removed_volume_mm3", "total_estimated_seconds"},
			"properties": map[string]any{
				"operations":               arrayOf(schemaRef("CutSimResult")),
				"total_removed_volume_mm3": numberType(),
				"total_estimated_seconds":  numberType(),
				"warnings":                 arrayOf(freeObject()),
			},
		},
		"ClearanceReport": map[string]any{
			"type":     "object",
			"required": []string{"collisions", "min_clearance_mm"},
			"properties": map[string]any{
				"collisions":       arrayOf(freeObject()),
				"min_clearance_mm": numberType(),
				"checked_moves":    integerType(),
			},
		},
		"RestartPlan": map[string]any{
			"type":     "object",
			"required": []string{"target_line", "program"},
			"properties": map[string]any{
				"target_line":     integerType(),
				"clearance_z_mm":  numberType(),
				"active_tool":     integerType(),
				"spindle_rpm":     numberType(),
				"modal_preamble":  arrayOf(stringType()),
				"program":         stringType(),
				"warnings":        arrayOf(stringType()),
			},
		},
		"VacuumPolicy": map[string]any{
			"type":     "object",
			"required": []string{"auto_enabled"},
			"properties": map[string]any{
				"auto_enabled":      boolType(),
				"pre_roll_seconds":  numberType(),
				"post_roll_seconds": numberType(),
				"pause_on_hold":     boolType(),
				"updated_at":        map[string]any{"type": "string", "format": "date-time"},
			},
		},
		"TelemetrySample": map[string]any{
			"type":     "object",
			"required": []string{"at", "state", "machine_mm", "work_mm"},
			"properties": map[string]any{
				"at":                   map[string]any{"type": "string", "format": "date-time"},
				"state":                stringType(),
				"machine_mm":           arrayOf(numberType()),
				"work_mm":              arrayOf(numberType()),
				"feed_mm_min":          numberType(),
				"feed_override_pct":    numberType(),
				"spindle_rpm":          numberType(),
				"target_rpm":           numberType(),
				"spindle_override_pct": numberType(),
				"spindle_temp_c":       map[string]any{"type": []string{"number", "null"}},
				"ext_on":               map[string]any{"type": []string{"boolean", "null"}},
				"progress_pct":         numberType(),
				"active_tool":          integerType(),
			},
		},
		"WatchdogPolicy": map[string]any{
			"type":     "object",
			"required": []string{"enabled", "rpm_droop_percent", "min_target_rpm", "consecutive_samples", "max_spindle_temp_c", "action"},
			"properties": map[string]any{
				"enabled":             boolType(),
				"rpm_droop_percent":   numberType(),
				"min_target_rpm":      numberType(),
				"consecutive_samples": integerType(),
				"max_spindle_temp_c":  numberType(),
				"action":              map[string]any{"type": "string", "enum": []string{"alert", "feed_drop_50", "hold"}},
				"updated_at":          map[string]any{"type": "string", "format": "date-time"},
			},
		},
		"FlightRecording": map[string]any{
			"type":     "object",
			"required": []string{"job_id", "started_at", "ended_at", "sample_count", "samples"},
			"properties": map[string]any{
				"job_id":             stringType(),
				"job_name":           stringType(),
				"started_at":         map[string]any{"type": "string", "format": "date-time"},
				"ended_at":           map[string]any{"type": "string", "format": "date-time"},
				"sample_count":       integerType(),
				"peak_rpm":           numberType(),
				"peak_temp_c":        numberType(),
				"min_rpm_under_load": numberType(),
				"alerts":             arrayOf(freeObject()),
				"samples":            arrayOf(schemaRef("TelemetrySample")),
			},
		},
		"ProbeCalibration": map[string]any{
			"type":     "object",
			"required": []string{"calibrated_ball_diameter_mm"},
			"properties": map[string]any{
				"calibrated_ball_diameter_mm": numberType(),
				"effective_ball_x_mm":         numberType(),
				"effective_ball_y_mm":         numberType(),
				"runout_x_mm":                 numberType(),
				"runout_y_mm":                 numberType(),
				"reference_kind":              stringType(),
				"calibrated_at":               map[string]any{"type": "string", "format": "date-time"},
			},
		},
		"FAIFeatureResult": map[string]any{
			"type":     "object",
			"required": []string{"id", "name", "kind", "nominal_mm", "measured_mm", "deviation_mm", "tolerance_plus_mm", "tolerance_minus_mm", "pass"},
			"properties": map[string]any{
				"id":                       stringType(),
				"name":                     stringType(),
				"kind":                     map[string]any{"type": "string", "enum": []string{"bore_diameter", "boss_width", "web_width", "pocket_width", "surface_z"}},
				"nominal_mm":               numberType(),
				"measured_mm":              numberType(),
				"deviation_mm":             numberType(),
				"tolerance_plus_mm":        numberType(),
				"tolerance_minus_mm":       numberType(),
				"pass":                     boolType(),
				"suggested_radial_comp_mm": numberType(),
				"probe_record_id":          stringType(),
				"error":                    stringType(),
			},
		},
		"FAIReport": map[string]any{
			"type":        "object",
			"description": "First-article inspection report summarizing feature probing against CAD tolerances.",
			"required":    []string{"id", "plan_id", "name", "passed", "pass_count", "fail_count", "features", "created_at", "completed_at"},
			"properties": map[string]any{
				"id":             stringType(),
				"plan_id":        stringType(),
				"name":           stringType(),
				"part_number":    stringType(),
				"setup_sheet_id": stringType(),
				"job_id":         stringType(),
				"passed":         boolType(),
				"pass_count":     integerType(),
				"fail_count":     integerType(),
				"features":       arrayOf(schemaRef("FAIFeatureResult")),
				"created_at":     map[string]any{"type": "string", "format": "date-time"},
				"completed_at":   map[string]any{"type": "string", "format": "date-time"},
			},
		},
		"SurfaceMap": map[string]any{
			"type":     "object",
			"required": []string{"id", "nx", "ny", "heights_mm"},
			"properties": map[string]any{
				"id":         stringType(),
				"name":       stringType(),
				"origin_mm":  arrayOf(numberType()),
				"size_mm":    arrayOf(numberType()),
				"nx":         integerType(),
				"ny":         integerType(),
				"heights_mm": arrayOf(numberType()),
				"created_at": map[string]any{"type": "string", "format": "date-time"},
			},
		},
		"RotateGCodeResult": map[string]any{
			"type":     "object",
			"required": []string{"program", "angle_deg", "transformed_moves"},
			"properties": map[string]any{
				"program":           stringType(),
				"angle_deg":         numberType(),
				"pivot_x":           numberType(),
				"pivot_y":           numberType(),
				"transformed_moves": integerType(),
				"transformed_arcs":  integerType(),
			},
		},
		"CamCraftContext": map[string]any{
			"type":        "object",
			"description": "Export bundle describing Carvera Air kinematics, active workspace stock and fixtures, and CNCdeck tool library for CamCraft.",
			"required":    []string{"machine", "tools", "exported_at"},
			"properties": map[string]any{
				"machine":        freeObject(),
				"workspace":      freeObject(),
				"work_origin_mm": arrayOf(numberType()),
				"stock_size_mm":  arrayOf(numberType()),
				"tools":          arrayOf(schemaRef("ToolDefinition")),
				"fixtures":       arrayOf(freeObject()),
				"exported_at":    map[string]any{"type": "string", "format": "date-time"},
				"urls": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"machine_mch":    stringType(),
						"tools_camtools": stringType(),
						"fixtures_stl":   stringType(),
					},
				},
			},
		},
		"VisualCheckpoint": map[string]any{
			"type":        "object",
			"description": "Metadata for an automated or manual camera snapshot captured at a machining milestone.",
			"required":    []string{"id", "stage", "captured_at", "content_type", "bytes", "sha256"},
			"properties": map[string]any{
				"id": stringType(),
				"stage": map[string]any{
					"type": "string",
					"enum": []string{"pre_probe", "post_tool_change", "pre_start", "mid_cut", "completed", "manual"},
				},
				"job_id":           stringType(),
				"setup_sheet_id":   stringType(),
				"operation_id":     stringType(),
				"captured_at":      map[string]any{"type": "string", "format": "date-time"},
				"content_type":     map[string]any{"type": "string", "enum": []string{"image/jpeg", "image/png", "image/webp"}},
				"bytes":            integerType(),
				"sha256":           stringType(),
				"machine_state":    stringType(),
				"machine_position": arrayOf(numberType()),
				"active_tool":      map[string]any{"type": []string{"integer", "null"}},
				"notes":            stringType(),
			},
		},
		"CaptureCheckpointRequest": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"stage": map[string]any{
					"type": "string",
					"enum": []string{"pre_probe", "post_tool_change", "pre_start", "mid_cut", "completed", "manual"},
				},
				"job_id":         stringType(),
				"setup_sheet_id": stringType(),
				"operation_id":   stringType(),
				"notes":          stringType(),
			},
		},
		"AudioDevice": map[string]any{
			"type":     "object",
			"required": []string{"id", "name", "backend"},
			"properties": map[string]any{
				"id":      stringType(),
				"name":    stringType(),
				"backend": stringType(),
			},
		},
		"AudioConfig": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"input":             stringType(),
				"rpm":               numberType(),
				"flutes":            integerType(),
				"auto_nudge":        boolType(),
				"chatter_threshold": numberType(),
			},
		},
		"AudioFrame": map[string]any{
			"type":     "object",
			"required": []string{"ts", "sample_rate_hz", "max_hz", "bins", "rms_db", "rpm", "flutes", "tooth_freq_hz", "chatter_index", "peak_chatter_hz", "chatter_active", "nudge_count", "status_text"},
			"properties": map[string]any{
				"ts":              map[string]any{"type": "string", "format": "date-time"},
				"sample_rate_hz":  integerType(),
				"max_hz":          numberType(),
				"bins":            arrayOf(integerType()),
				"rms_db":          numberType(),
				"rpm":             numberType(),
				"flutes":          integerType(),
				"tooth_freq_hz":   numberType(),
				"chatter_index":   numberType(),
				"peak_chatter_hz": numberType(),
				"chatter_active":  boolType(),
				"nudge_count":     integerType(),
				"status_text":     stringType(),
			},
		},
		"AudioStatus": map[string]any{
			"type":     "object",
			"required": []string{"running", "configured_input", "active_input", "backend", "sample_rate_hz", "max_hz", "rpm", "flutes", "tooth_freq_hz", "auto_nudge", "chatter_threshold", "chatter_index", "peak_chatter_hz", "chatter_active", "nudge_count", "status_text", "devices"},
			"properties": map[string]any{
				"running":           boolType(),
				"configured_input":  stringType(),
				"active_input":      stringType(),
				"backend":           stringType(),
				"sample_rate_hz":    integerType(),
				"max_hz":            numberType(),
				"rpm":               numberType(),
				"flutes":            integerType(),
				"tooth_freq_hz":     numberType(),
				"auto_nudge":        boolType(),
				"chatter_threshold": numberType(),
				"chatter_index":     numberType(),
				"peak_chatter_hz":   numberType(),
				"chatter_active":    boolType(),
				"nudge_count":       integerType(),
				"last_nudge_at":     stringType(),
				"last_error":        stringType(),
				"status_text":       stringType(),
				"devices":           arrayOf(schemaRef("AudioDevice")),
			},
		},
		"JSONRPCRequest": map[string]any{
			"type":     "object",
			"required": []string{"jsonrpc", "method"},
			"properties": map[string]any{
				"jsonrpc": map[string]any{"type": "string", "const": "2.0"},
				"id":      map[string]any{"type": []string{"string", "integer", "null"}},
				"method":  stringType(),
				"params":  freeObject(),
			},
		},
		"JSONRPCResponse": map[string]any{
			"type":     "object",
			"required": []string{"jsonrpc"},
			"properties": map[string]any{
				"jsonrpc": map[string]any{"type": "string", "const": "2.0"},
				"id":      map[string]any{"type": []string{"string", "integer", "null"}},
				"result":  freeObject(),
				"error":   freeObject(),
			},
		},
	}
}
