package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// promotionResumeEvery is how often marked replica promotions are looked for again.
const promotionResumeEvery = time.Minute

// containerAddRecoveryEvery is how often interrupted adds into project containers are looked for again.
const containerAddRecoveryEvery = 5 * time.Minute

// startRecovery finishes or rolls back at start what a dead process left, each under the project's lease so a live
// run is left alone: a database add (EXC-426), then adds into project containers (EXC-943) and replica promotions
// (EXC-956), which are looked for again until the server is told to stop, because a deploy can stop the pod that
// held a run after the new one looked.
func startRecovery(provSvc *service.ProvisioningService) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	go func() {
		defer stop()
		if ids := provSvc.RecoverInterruptedDatabaseAdds(context.WithoutCancel(ctx)); len(ids) > 0 {
			log.Printf("recovered interrupted database adds: %v", ids)
		}
		go provSvc.RunContainerAddRecovery(ctx, containerAddRecoveryEvery)
		provSvc.RunPromotionResumes(ctx, promotionResumeEvery)
	}()
}
