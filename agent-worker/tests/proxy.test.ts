/**
 * The time limits of the four dispatchers that applyProxyConfig() can set, with
 * the real undici: a server (or proxy) on localhost that goes silent, and a
 * short limit instead of the 10 minutes.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as http from "node:http";
import type { AddressInfo } from "node:net";

vi.mock("../src/provider-timeout.js", () => ({ PROVIDER_TIMEOUT_MS: 200 }));

const PROXY_VARS = ["HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"];

describe("applyProxyConfig time limits", () => {
  let server: http.Server;
  let url: string;
  /** Request targets that the server saw: a full URL when it is used as a proxy. */
  let seen: string[];

  beforeEach(async () => {
    vi.resetModules(); // proxy.ts reads the proxy variables when it is loaded
    for (const name of PROXY_VARS) vi.stubEnv(name, "");
    seen = [];
    server = http.createServer((req, res) => {
      seen.push(req.url ?? "");
      if (req.url?.endsWith("/silent-body")) res.write("first part");
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
  });

  afterEach(async () => {
    vi.unstubAllEnvs();
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  });

  describe.each([
    ["the proxy of the settings", "settings", true],
    ["a settings proxy that is off for the LLM", "off", false],
    ["the proxy of the container", "container", true],
    ["no proxy", "none", false],
  ])("with %s", (_name, mode, proxied) => {
    it.each([
      ["no response headers", "/silent", "UND_ERR_HEADERS_TIMEOUT"],
      ["silence in the body", "/silent-body", "UND_ERR_BODY_TIMEOUT"],
    ])("end a request with %s", async (_case, path, code) => {
      if (mode === "container") vi.stubEnv("HTTP_PROXY", url);
      const { applyProxyConfig } = await import("../src/proxy.js");
      applyProxyConfig(
        mode === "settings" || mode === "off"
          ? {
              url,
              no_proxy: "",
              llm_enabled: mode === "settings",
              slack_enabled: false,
              zabbix_enabled: false,
              victoria_metrics_enabled: false,
            }
          : undefined,
      );
      const target = `${proxied ? "http://llm.test" : url}${path}`;
      const error = await fetch(target).then((res) => res.text()).then(() => undefined, (err) => err);
      expect(error?.cause?.code).toBe(code);
      expect(seen).toEqual([proxied ? target : path]);
    }, 5_000);
  });
});
