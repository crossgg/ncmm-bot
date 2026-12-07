//go:build ignore

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

type pluginTarget struct {
	Name string
	Pkg  string
}

func main() {
	repoDir, err := os.Getwd()
	if err != nil {
		fatalf("获取当前目录失败: %v", err)
	}
	outBase := filepath.Dir(repoDir)
	if len(os.Args) > 1 && os.Args[1] != "" {
		outBase = os.Args[1]
	}

	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}

	targets := []pluginTarget{
		{Name: "qqbot", Pkg: "./qqbot"},
		{Name: "tgbot", Pkg: "./tgbot"},
		{Name: "feishu", Pkg: "./feishu"},
	}

	for _, t := range targets {
		destDir := filepath.Join(outBase, "ncmm-"+t.Name)
		if err := os.MkdirAll(destDir, 0755); err != nil {
			fatalf("创建输出目录 %s 失败: %v", destDir, err)
		}

		outBin := filepath.Join(destDir, "ncmm-"+t.Name+ext)
		fmt.Printf("==> 编译 %s -> %s\n", t.Name, outBin)
		cmd := exec.Command("go", "build", "-ldflags=-s -w", "-o", outBin, t.Pkg)
		cmd.Dir = repoDir
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fatalf("编译 %s 失败: %v", t.Name, err)
		}

		// 复制元数据与示例配置（绝不覆盖已有 config.yaml 与 source.json）
		srcSub := filepath.Join(repoDir, t.Name)
		for _, f := range []string{"plugin.json", "config.yaml.example", "README.md"} {
			src := filepath.Join(srcSub, f)
			data, err := os.ReadFile(src)
			if err != nil {
				continue
			}
			if err := os.WriteFile(filepath.Join(destDir, f), data, 0644); err != nil {
				fatalf("复制 %s 失败: %v", f, err)
			}
		}
	}

	fmt.Printf("\n✅ 全部 3 个机器人插件已编译输出至: %s\\ncmm-{qqbot,tgbot,feishu}\n", outBase)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "❌ "+format+"\n", args...)
	os.Exit(1)
}
