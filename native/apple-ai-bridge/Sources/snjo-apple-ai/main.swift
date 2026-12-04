// snjo-apple-ai: a stdio JSON-RPC 2.0 helper (one JSON object per line) that
// exposes Apple's on-device Foundation Models to the Snjo runtime.
//
//   protocol.version      -> {protocol, helper}
//   ai.provider.health    -> {available, reason?, variant?, contextSize?}
//   ai.generate           -> {content, elapsedMs}
//
// Requests are handled one at a time: on-device inference is serialized anyway.
// Logs go to stderr. The helper exits when stdin reaches EOF.

import Foundation
import FoundationModels

let protocolVersion = 1
let helperName = "snjo-apple-ai 0.1.0"

// MARK: - JSON helpers

typealias JSON = [String: Any]

func parseJSON(_ line: String) -> JSON? {
    guard let data = line.data(using: .utf8),
          let obj = try? JSONSerialization.jsonObject(with: data) as? JSON else { return nil }
    return obj
}

func emit(_ obj: JSON) {
    guard let data = try? JSONSerialization.data(withJSONObject: obj, options: [.sortedKeys]),
          var line = String(data: data, encoding: .utf8) else { return }
    line.append("\n")
    FileHandle.standardOutput.write(Data(line.utf8))
}

func reply(id: Any, result: Any) { emit(["jsonrpc": "2.0", "id": id, "result": result]) }

func fail(id: Any, code: Int, message: String, data: JSON? = nil) {
    var err: JSON = ["code": code, "message": message]
    if let data { err["data"] = data }
    emit(["jsonrpc": "2.0", "id": id, "error": err])
}

func log(_ s: String) { FileHandle.standardError.write(Data(("snjo-apple-ai: " + s + "\n").utf8)) }

struct RPCError: Error, @unchecked Sendable {
    let code: Int
    let message: String
    var data: JSON? = nil
}

// MARK: - Schema translation
//
// The caller describes the wanted output with a small JSON-Schema subset:
//   {"type":"object","properties":{...},"required":[...]}   (also "description")
//   {"type":"string","enum":[...]} | {"type":"string|integer|number|boolean"}
//   {"type":"array","items":{...}}

func dynamicSchema(_ spec: JSON, name: String, depth: Int = 0) throws -> DynamicGenerationSchema {
    guard depth < 6 else { throw RPCError(code: -32602, message: "schema nested too deeply") }
    let description = spec["description"] as? String
    switch spec["type"] as? String {
    case "object":
        let props = spec["properties"] as? JSON ?? [:]
        let required = Set(spec["required"] as? [String] ?? Array(props.keys))
        let properties = try props.keys.sorted().map { key -> DynamicGenerationSchema.Property in
            guard let child = props[key] as? JSON else {
                throw RPCError(code: -32602, message: "property \(key) is not a schema object")
            }
            return DynamicGenerationSchema.Property(
                name: key,
                description: child["description"] as? String,
                schema: try dynamicSchema(child, name: key, depth: depth + 1),
                isOptional: !required.contains(key))
        }
        return DynamicGenerationSchema(name: name, description: description, properties: properties)
    case "string":
        if let values = spec["enum"] as? [String], !values.isEmpty {
            return DynamicGenerationSchema(name: name, description: description, anyOf: values)
        }
        return DynamicGenerationSchema(type: String.self)
    case "integer": return DynamicGenerationSchema(type: Int.self)
    case "number": return DynamicGenerationSchema(type: Double.self)
    case "boolean": return DynamicGenerationSchema(type: Bool.self)
    case "array":
        guard let items = spec["items"] as? JSON else {
            throw RPCError(code: -32602, message: "array schema needs items")
        }
        return DynamicGenerationSchema(arrayOf: try dynamicSchema(items, name: name + "Item", depth: depth + 1))
    default:
        throw RPCError(code: -32602, message: "unsupported schema type in \(name)")
    }
}

// MARK: - Methods

func availabilityInfo() -> JSON {
    let model = SystemLanguageModel.default
    var info: JSON = [:]
    switch model.availability {
    case .available:
        info["available"] = true
        if #available(macOS 27.0, *) { info["variant"] = model.variant.displayName }
        info["contextSize"] = model.contextSize
    case .unavailable(let reason):
        info["available"] = false
        info["reason"] = String(describing: reason)
    }
    return info
}

func generate(_ params: JSON) async throws -> JSON {
    guard case .available = SystemLanguageModel.default.availability else {
        throw RPCError(code: -32010, message: "model unavailable", data: availabilityInfo())
    }
    guard let prompt = params["prompt"] as? String, !prompt.isEmpty else {
        throw RPCError(code: -32602, message: "prompt is required")
    }
    guard let schemaSpec = params["schema"] as? JSON else {
        throw RPCError(code: -32602, message: "schema is required")
    }
    let schema = try GenerationSchema(root: try dynamicSchema(schemaSpec, name: "Output"), dependencies: [])
    let session: LanguageModelSession
    if let instructions = params["instructions"] as? String, !instructions.isEmpty {
        session = LanguageModelSession(instructions: instructions)
    } else {
        session = LanguageModelSession()
    }
    let started = Date()
    do {
        let response = try await session.respond(to: prompt, schema: schema)
        guard let content = parseJSON(response.content.jsonString) else {
            throw RPCError(code: -32011, message: "model output was not a JSON object")
        }
        return ["content": content, "elapsedMs": Int(Date().timeIntervalSince(started) * 1000)]
    } catch let e as RPCError {
        throw e
    } catch {
        throw RPCError(code: -32012, message: "generation failed", data: ["detail": String(describing: error)])
    }
}

func handle(_ request: JSON) async {
    guard let method = request["method"] as? String else { return }
    guard let id = request["id"] else { return } // notifications get no reply
    let params = request["params"] as? JSON ?? [:]
    do {
        switch method {
        case "protocol.version":
            reply(id: id, result: ["protocol": protocolVersion, "helper": helperName])
        case "ai.provider.health":
            reply(id: id, result: availabilityInfo())
        case "ai.generate":
            reply(id: id, result: try await generate(params))
        default:
            fail(id: id, code: -32601, message: "method not found: \(method)")
        }
    } catch let e as RPCError {
        fail(id: id, code: e.code, message: e.message, data: e.data)
    } catch {
        fail(id: id, code: -32603, message: String(describing: error))
    }
}

// MARK: - Main loop

while let line = readLine(strippingNewline: true) {
    if line.isEmpty { continue }
    guard let request = parseJSON(line) else {
        emit(["jsonrpc": "2.0", "id": NSNull(), "error": ["code": -32700, "message": "parse error"] as JSON])
        continue
    }
    await handle(request)
}
log("stdin closed, exiting")
