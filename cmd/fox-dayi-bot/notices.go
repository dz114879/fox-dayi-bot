package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode/utf8"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/templates"
)

func initializeNotices(ctx context.Context, path, file string, confirm bool, out io.Writer) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("读取文案文件失败: %w", err)
	}
	if !utf8.Valid(data) {
		return errors.New("请提供 UTF-8 JSON 文件")
	}
	var seed templates.Seed
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&seed) != nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("请核对初始化 JSON 格式及字段")
	}
	c, err := seed.Catalog()
	if err != nil {
		return err
	}
	if !confirm {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(c); err != nil {
			return fmt.Errorf("输出文案预览失败: %w", err)
		}
		return nil
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	store, err := catalog.Open(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	if err = templates.Initialize(ctx, store.DB(), c); err != nil {
		return err
	}
	if _, err = fmt.Fprintln(out, "文案已初始化，请离线执行 -check 核对待办。"); err != nil {
		return fmt.Errorf("文案已初始化，输出回执失败: %w", err)
	}
	return nil
}
