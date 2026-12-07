package main

import botcore "github.com/crossgg/ncmm-bot/core"

type RotatingFileWriter = botcore.RotatingFileWriter

func NewRotatingFileWriter(filename string, maxSize int64, maxFiles int) (*RotatingFileWriter, error) {
	return botcore.NewRotatingFileWriter(filename, maxSize, maxFiles)
}
