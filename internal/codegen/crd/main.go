package main

import (
	"os"

	helmcontrollercrds "github.com/k3s-io/helm-controller/pkg/crds"
	lockercrd "github.com/rancher/prometheus-federator/internal/helm-locker/crd"
	helmprojectcrds "github.com/rancher/prometheus-federator/internal/helm-project-operator/crd"
	commoncrds "github.com/rancher/prometheus-federator/internal/helmcommon/pkg/crds"
	"github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/runtime"
)

func main() {
	logrus.Info("Cleaning up CRDs")
	if err := os.RemoveAll("./crds"); err != nil {
		logrus.Fatal(err)
	}

	crdPath := "./crds"
	depCrdPath := "./crds/dep"
	tracker := commoncrds.NewCRDTracker(
		append(
			lockercrd.Required(),
			helmprojectcrds.Required()...,
		),
	)

	helmControllerCRDs, err := helmcontrollercrds.List()
	if err != nil {
		logrus.Fatal(err)
	}
	depObjs := make([]runtime.Object, 0, len(helmControllerCRDs))
	for _, c := range helmControllerCRDs {
		depObjs = append(depObjs, c)
	}
	logrus.Infof("Writing CRDS to %s", crdPath)
	if err := commoncrds.WriteFiles(tracker, crdPath); err != nil {
		logrus.Fatal(err)
	}
	logrus.Infof("Writing CRD dependencies to %s", depCrdPath)
	if err := commoncrds.WriteObjects(depCrdPath, depObjs); err != nil {
		logrus.Fatal(err)
	}

}
