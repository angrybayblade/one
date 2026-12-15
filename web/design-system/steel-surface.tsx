"use client";

import { useEffect, useRef, useState } from "react";
import { SILVER_FINISH_LIFT } from "./tokens";

export type SteelSettings = {
  roughness: number;
  grain: number;
  finish: "mixed" | "dark" | "silver";
};
export type RendererState = "starting" | "webgl" | "fallback";

const vertex = `
attribute vec2 position;
varying vec2 uv;
void main() {
  uv = position * .5 + .5;
  gl_Position = vec4(position, 0., 1.);
}`;

// Evenly lit, procedural brushed steel. The material is independent of the
// cursor and viewport; component-local canvases move with normal DOM scrolling.
const fragment = `
precision highp float;
varying vec2 uv;
uniform vec2 size;
uniform vec2 origin;
uniform float roughness;
uniform float grain;
uniform float silver;
uniform float radius;
uniform float reflectionHeight;
uniform float action;
uniform float finishLift;
float hash(float column, float row) {
  return fract(sin(dot(vec2(column, row), vec2(127.1, 31.7))) * 43758.5453);
}
float noise(float p, float row) {
  float i = floor(p), f = fract(p);
  return mix(hash(i, row), hash(i + 1., row), f * f * (3. - 2. * f));
}
float box(vec2 p, vec2 b, float r) {
  vec2 q = abs(p) - b + r;
  return min(max(q.x, q.y), 0.) + length(max(q, 0.)) - r;
}
void main() {
  vec2 local = vec2(uv.x, 1. - uv.y) * size;
  vec2 world = local + origin;
  float d = box(local - size * .5, size * .5, radius);
  float mask = 1. - smoothstep(-.7, .7, d);
  if (mask < .01) discard;
  // Brush marks taper across the sheet instead of forming full-width scanlines.
  float row = floor(world.y * 2.);
  float brush = noise(world.x * .012, row) - .5;
  float micro = noise(world.x * .16, row + 97.) - .5;
  float edge = 1. - smoothstep(0., 1., -d);
  float top = 1. - smoothstep(0., 5., local.y);
  float bottom = 1. - smoothstep(0., 4., size.y - local.y);
  float value = mix(.074, .58, silver) + (action * .09 + finishLift) * silver;
  float brushing = mix(.023, .052, roughness);
  value += (brush * brushing + micro * .015) * grain * mix(.68, 1., silver);
  // Fixed satin reflection and a shallow lip, local to each machined part.
  float slope = .5 - local.y / reflectionHeight;
  value += slope * mix(.024, .065, silver);
  value += action * (1. - silver) * .10;
  value += edge * mix(.025, .05, silver) + top * .04 - bottom * .024;
  vec3 color = vec3(value * .965, value * .99, value * 1.025);
  gl_FragColor = vec4(color, mask);
}`;

export function SteelSurface({
  root,
  settings,
  onState,
}: {
  root: React.RefObject<HTMLDivElement | null>;
  settings: SteelSettings;
  onState: (state: RendererState) => void;
}) {
  const current = useRef(settings);
  const requestDraw = useRef<() => void>(() => {});
  const [generation, setGeneration] = useState(0);
  useEffect(() => {
    current.current = settings;
    requestDraw.current();
  }, [settings]);

  useEffect(() => {
    const container = root.current;
    if (!container) return;
    // Render through one offscreen WebGL context, then copy the material into
    // canvases owned by the actual DOM surfaces. The browser compositor scrolls
    // those pixels with their component, independently of JS and GPU frame rate.
    const element = document.createElement("canvas");
    const gl = element.getContext("webgl", {
      alpha: true,
      antialias: false,
      premultipliedAlpha: false,
      powerPreference: "low-power",
      preserveDrawingBuffer: false,
    });
    if (!gl) {
      onState("fallback");
      return;
    }
    const compile = (type: number, source: string) => {
      const shader = gl.createShader(type);
      if (!shader) return null;
      gl.shaderSource(shader, source);
      gl.compileShader(shader);
      if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) {
        gl.deleteShader(shader);
        return null;
      }
      return shader;
    };
    const vs = compile(gl.VERTEX_SHADER, vertex);
    const fs = compile(gl.FRAGMENT_SHADER, fragment);
    const program = gl.createProgram();
    if (!vs || !fs || !program) {
      if (vs) gl.deleteShader(vs);
      if (fs) gl.deleteShader(fs);
      if (program) gl.deleteProgram(program);
      onState("fallback");
      return;
    }
    gl.attachShader(program, vs);
    gl.attachShader(program, fs);
    gl.linkProgram(program);
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) {
      gl.deleteProgram(program);
      gl.deleteShader(vs);
      gl.deleteShader(fs);
      onState("fallback");
      return;
    }
    const buffer = gl.createBuffer();
    gl.bindBuffer(gl.ARRAY_BUFFER, buffer);
    gl.bufferData(
      gl.ARRAY_BUFFER,
      new Float32Array([-1, -1, 1, -1, -1, 1, -1, 1, 1, -1, 1, 1]),
      gl.STATIC_DRAW,
    );
    gl.useProgram(program);
    const position = gl.getAttribLocation(program, "position");
    gl.enableVertexAttribArray(position);
    gl.vertexAttribPointer(position, 2, gl.FLOAT, false, 0, 0);
    const uniforms = Object.fromEntries(
      [
        "size",
        "origin",
        "roughness",
        "grain",
        "silver",
        "radius",
        "reflectionHeight",
        "action",
        "finishLift",
      ].map((name) => [name, gl.getUniformLocation(program, name)]),
    );
    type Surface = {
      canvas: HTMLCanvasElement;
      context: CanvasRenderingContext2D;
    };
    const surfaces = new Map<HTMLElement, Surface>();
    const syncSurfaces = () => {
      for (const [host, surface] of surfaces) {
        if (!container.contains(host) || !host.hasAttribute("data-steel")) {
          surface.canvas.remove();
          host.removeAttribute("data-steel-painted");
          surfaces.delete(host);
        }
      }
      for (const host of container.querySelectorAll<HTMLElement>(
        "[data-steel]",
      )) {
        if (host.closest("dialog")) continue;
        const existing = surfaces.get(host);
        if (existing) {
          if (existing.canvas.parentElement !== host) {
            host.prepend(existing.canvas);
          }
          continue;
        }
        const canvas = document.createElement("canvas");
        const context = canvas.getContext("2d");
        if (!context) continue;
        canvas.setAttribute("aria-hidden", "true");
        canvas.setAttribute("data-steel-canvas", "");
        canvas.style.cssText =
          "position:absolute;inset:0;width:100%;height:100%;border-radius:inherit;pointer-events:none;z-index:-1;";
        host.prepend(canvas);
        surfaces.set(host, { canvas, context });
      }
    };
    let frame = 0;
    let disposed = false;
    const draw = () => {
      frame = 0;
      if (disposed || document.hidden || gl.isContextLost()) return;
      syncSurfaces();
      const dpr = Math.min(window.devicePixelRatio || 1, 1.5);
      const values = current.current;
      for (const [host, surface] of surfaces) {
        const rect = host.getBoundingClientRect();
        // Static materials are painted for offscreen components too; scrolling
        // never needs a redraw and cannot move a lighting overlay over the page.
        if (rect.width < 1 || rect.height < 1) continue;
        const cssWidth = host.clientWidth;
        const cssHeight = host.clientHeight;
        const w = Math.max(1, Math.round(cssWidth * dpr));
        const h = Math.max(1, Math.round(cssHeight * dpr));
        if (element.width !== w || element.height !== h) {
          element.width = w;
          element.height = h;
        }
        gl.viewport(0, 0, w, h);
        gl.clearColor(0, 0, 0, 0);
        gl.clear(gl.COLOR_BUFFER_BIT);
        gl.useProgram(program);
        gl.uniform1f(uniforms.roughness, values.roughness);
        gl.uniform1f(uniforms.grain, values.grain);
        gl.uniform2f(uniforms.size, cssWidth, cssHeight);
        gl.uniform2f(
          uniforms.origin,
          rect.left + host.clientLeft + window.scrollX,
          rect.top + host.clientTop + window.scrollY,
        );
        const silver =
          (values.finish === "silver" && host.dataset.steel !== "control") ||
          (values.finish === "mixed" && host.dataset.steel === "silver");
        gl.uniform1f(uniforms.silver, silver ? 1 : 0);
        // Short graphite panels show the top of the same satin reflection
        // as the 528px fleet specimen. Only the edge bevel follows the cut.
        gl.uniform1f(
          uniforms.reflectionHeight,
          !silver && host.tagName === "SECTION" ? Math.max(528, cssHeight) : cssHeight,
        );
        gl.uniform1f(
          uniforms.finishLift,
          // Silver surface: 0.64 × 1.10 = 0.704 (0.58 base + 0.124 lift).
          values.finish === "silver" ? SILVER_FINISH_LIFT : 0,
        );
        gl.uniform1f(
          uniforms.action,
          host.tagName === "BUTTON" && host.dataset.steel === "silver" ? 1 : 0,
        );
        gl.uniform1f(
          uniforms.radius,
          Math.min(
            parseFloat(getComputedStyle(host).borderTopLeftRadius) || 0,
            cssHeight / 2,
          ),
        );
        gl.drawArrays(gl.TRIANGLES, 0, 6);
        if (surface.canvas.width !== w || surface.canvas.height !== h) {
          surface.canvas.width = w;
          surface.canvas.height = h;
        }
        surface.context.clearRect(0, 0, w, h);
        surface.context.drawImage(element, 0, 0);
        host.setAttribute("data-steel-painted", "");
      }
      onState("webgl");
    };
    const schedule = () => {
      if (!frame && !disposed) frame = requestAnimationFrame(draw);
    };
    requestDraw.current = schedule;
    const lost = (event: Event) => {
      event.preventDefault();
      cancelAnimationFrame(frame);
      frame = 0;
      for (const [host, surface] of surfaces) {
        surface.context.clearRect(
          0,
          0,
          surface.canvas.width,
          surface.canvas.height,
        );
        host.removeAttribute("data-steel-painted");
      }
      onState("fallback");
    };
    const restored = () => setGeneration((value) => value + 1);
    const observer = new ResizeObserver(schedule);
    observer.observe(container);
    const mutations = new MutationObserver(schedule);
    syncSurfaces();
    mutations.observe(container, {
      childList: true,
      subtree: true,
      attributes: true,
      attributeFilter: ["data-steel", "class", "open"],
    });
    window.addEventListener("resize", schedule);
    document.addEventListener("visibilitychange", schedule);
    element.addEventListener("webglcontextlost", lost);
    element.addEventListener("webglcontextrestored", restored);
    schedule();
    return () => {
      disposed = true;
      requestDraw.current = () => {};
      cancelAnimationFrame(frame);
      observer.disconnect();
      mutations.disconnect();
      window.removeEventListener("resize", schedule);
      document.removeEventListener("visibilitychange", schedule);
      element.removeEventListener("webglcontextlost", lost);
      element.removeEventListener("webglcontextrestored", restored);
      for (const [host, surface] of surfaces) {
        surface.canvas.remove();
        host.removeAttribute("data-steel-painted");
      }
      surfaces.clear();
      gl.deleteBuffer(buffer);
      gl.deleteProgram(program);
      gl.deleteShader(vs);
      gl.deleteShader(fs);
    };
  }, [generation, onState, root]);

  return null;
}
