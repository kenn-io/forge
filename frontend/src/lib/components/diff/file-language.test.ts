import { describe, expect, it } from "vite-plus/test";
import { fileLanguage } from "./file-language.js";

describe("fileLanguage", () => {
  it("reads Objective-C directives in .m files", () => {
    const text = '#import "AppDelegate.h"\n\n@implementation AppDelegate\n- (void)run { }\n@end\n';

    expect(fileLanguage("Sources/AppDelegate.m", text)).toBe("objective-c");
  });

  it("prefers Objective-C when a C function pointer looks like a Wolfram comment", () => {
    const text = '#import "Runner.h"\n\nstatic void (*handler)(char *)\n    = NULL;\n';

    expect(fileLanguage("Runner.m", text)).toBe("objective-c");
  });

  it("reads Wolfram comments in .m files", () => {
    const text = '(* ::Package:: *)\nBeginPackage["Geometry`"]\nArea[r_] := Pi r^2\n';

    expect(fileLanguage("Geometry.m", text)).toBe("wolfram");
  });

  it("reads MATLAB comments in .m files", () => {
    const text = "% Compute the area\nfunction a = area(r)\n  a = pi * r^2;\nend\n";

    expect(fileLanguage("area.m", text)).toBe("matlab");
  });

  it("falls back to Objective-C for .m text without a clear sign", () => {
    expect(fileLanguage("Sources/Helpers.m", "  return value;\n")).toBe("objective-c");
  });

  it("uses the filename mapping for other extensions", () => {
    expect(fileLanguage("main.go", "% not a comment in Go\n")).toBe("go");
  });
});
