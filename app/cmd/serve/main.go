package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"hongguo-pc/internal/account"
	"hongguo-pc/internal/hg"
	"hongguo-pc/internal/media"
	"hongguo-pc/internal/server"
	"hongguo-pc/internal/store"
	"hongguo-pc/internal/web"
)

func main() {
	root := "./_dev"
	os.MkdirAll(filepath.Join(root, "media"), 0o755)
	os.MkdirAll(filepath.Join(root, "covers"), 0o755)
	hc, err := hg.New(filepath.Join(root, "anonymous.json"))
	if err != nil {
		panic(err)
	}
	st, err := store.Open(filepath.Join(root, "library.json"))
	if err != nil {
		panic(err)
	}
	mm := media.New(filepath.Join(root, "media"), hc, 4<<30)
	listCache := store.OpenListCache(filepath.Join(root, "lists.json"))
	webFS := web.FS()
	accMgr := account.NewManager(filepath.Join(root, "anonymous.json"), filepath.Join(root, "account.json"))
	accMgr.Load()
	official, _ := account.NewOfficialProxy(accMgr, "https://hongguoduanju.com/")
	lnOfficial, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Println("官网反代端口失败：", err)
	} else {
		go http.Serve(lnOfficial, official)
	}
	srv := &server.Server{HG: hc, Media: mm, Store: st, Web: webFS, Cover: filepath.Join(root, "covers"), Version: "dev", Log: log.Default(), Cache: listCache, Acc: accMgr,
		OfficialURL: func() string {
			if lnOfficial == nil {
				return ""
			}
			return "http://" + lnOfficial.Addr().String() + "/"
		}()}
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = "127.0.0.1:8765"
	}
	log.Println("dev server on", addr)
	http.ListenAndServe(addr, srv.Handler())
}
