package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"energy-utility/internal/config"
	"energy-utility/internal/store"
)

func main() {
	cfgPath := flag.String("config", "config.yaml", "path to config file")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	ctx := context.Background()
	s3raw, err := store.New(ctx, cfg.S3)
	if err != nil {
		log.Fatalf("init s3: %v", err)
	}
	var s3 store.Store = s3raw
	if cfg.CacheDir != "" {
		s3 = store.NewCached(s3raw, cfg.CacheDir)
		log.Printf("local cache: %s", cfg.CacheDir)
	}

	subcommand := flag.Arg(0)
	switch subcommand {
	case "upload-solax":
		if err := uploadSolax(ctx, s3); err != nil {
			log.Fatalf("upload-solax: %v", err)
		}

	case "fetch-solax":
		fs := flag.NewFlagSet("fetch-solax", flag.ExitOnError)
		sinceStr := fs.String("since", "", "stop at this date YYYY-MM-DD (e.g. installation date)")
		fs.Parse(flag.Args()[1:])

		var since *time.Time
		if *sinceStr != "" {
			t, err := time.Parse("2006-01-02", *sinceStr)
			if err != nil {
				log.Fatalf("invalid --since date: %v", err)
			}
			since = &t
		}
		if err := fetchSolax(ctx, cfg, s3, since); err != nil {
			log.Fatalf("fetch-solax: %v", err)
		}

	case "fetch-octopus":
		fs := flag.NewFlagSet("fetch-octopus", flag.ExitOnError)
		regionsStr := fs.String("regions", "", "comma-separated DNO regions to fetch (default: all)")
		fs.Parse(flag.Args()[1:])
		if err := fetchOctopus(ctx, cfg, s3, *regionsStr); err != nil {
			log.Fatalf("fetch-octopus: %v", err)
		}

	case "fetch-tariffs":
		if err := fetchTariffs(ctx, cfg, s3); err != nil {
			log.Fatalf("fetch-tariffs: %v", err)
		}

	case "fetch-axle":
		if err := fetchAxle(ctx, cfg, s3); err != nil {
			log.Fatalf("fetch-axle: %v", err)
		}

	case "compare":
		runCompare(ctx, cfg, s3, flag.Args()[1:])

	default:
		fmt.Fprintln(os.Stderr, "usage: harvest -config config.yaml <upload-solax|fetch-solax|fetch-octopus|fetch-tariffs|fetch-axle|compare>")
		fmt.Fprintln(os.Stderr, "  upload-solax               upload local solax/data/ files to S3")
		fmt.Fprintln(os.Stderr, "  fetch-solax [--since DATE]  fetch from SolaX Cloud into S3")
		fmt.Fprintln(os.Stderr, "  fetch-octopus [--regions A,B,C,...]  fetch Octopus rates and consumption")
		fmt.Fprintln(os.Stderr, "  fetch-tariffs              fetch real tariff agreement history + unit rates + standing charges")
		fmt.Fprintln(os.Stderr, "  fetch-axle                 fetch Axle VPP rewards balance + transaction history")
		fmt.Fprintln(os.Stderr, "  compare [--days N] [--from D --to D] [--compare-from D --compare-to D] [--region X]")
		os.Exit(1)
	}
}
