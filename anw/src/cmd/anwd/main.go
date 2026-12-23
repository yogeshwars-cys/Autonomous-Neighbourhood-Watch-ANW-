// Command anwd runs one ANW agent as a service on a real machine. See
// docs/milestone-17-deployment.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"anw/internal/agent"
	"anw/internal/deploy"
)

func main() {
	config := flag.String("config", "anwd.json", "config file")
	check := flag.Bool("check", false, "check the config and exit")
	key := flag.String("key", "", "print the public key in this key file, creating it if needed, and exit")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)

	if *key != "" {
		id, err := agent.LoadIdentity(*key)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%x\n", []byte(id.Public))
		return
	}
	c, err := deploy.LoadConfig(*config)
	if err != nil {
		log.Fatal(err)
	}
	if *check {
		fmt.Println("config ok")
		return
	}
	log.SetPrefix("[" + c.ID + "] ")
	if len(c.Roster) == 0 {
		log.Print("no roster: any node that can reach this port may join")
	}
	if len(c.Assets) == 0 && len(c.Peers) > 0 {
		log.Print("no shared assets: nodes compare host load, and ones that are busy at different times will distrust each other")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	n, err := deploy.NewNode(ctx, c)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on %s, watching %v and %d asset(s), commands allowed: %v", c.Listen, c.Host, len(c.Assets), c.AllowCommands)
	if err := n.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
