package main_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	k3shelmv1 "github.com/k3s-io/helm-controller/pkg/apis/helm.cattle.io/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	v1alpha1 "github.com/rancher/prometheus-federator/internal/helm-project-operator/apis/helm.cattle.io/v1alpha1"
	. "github.com/rancher/prometheus-federator/internal/test/k8smatch"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	authProjectID       = "p-auth"
	authProjectNS       = "auth-project"
	authRegistrationNS  = "cattle-project-p-auth"
	authChartName       = "auth-proof"
	authChartVersion    = "0.1.0"
	authPHCName         = "auth-chart"
	authSecretName      = "chart-repo-auth"
	authCAConfigMapName = "chart-repo-ca"
	authRepoNamespace   = "chart-auth-e2e"
	authRepoService     = "chart-auth-repo"
	authRepoUser        = "chartreader"
	authRepoPassword    = "secret"
	authProofValue      = "private-https-repo"
)

// registerManagedChartAuthSpecs adds the private-repository case to the ordered
// suite after the embedded-chart specs. It upgrades the release installed there
// so the chart and the binary are exercised together.
func registerManagedChartAuthSpecs() {
	var repoURL string

	When("a private https chart repository is configured", func() {
		BeforeAll(func() {
			repoHost := authRepoService + "." + authRepoNamespace + ".svc.cluster.local"
			repoURL = "https://" + repoHost + ":8443"

			caPEM, certPEM, keyPEM := repoCerts(repoHost)
			chartTGZ, indexYAML := packagePrivateChart(repoURL)

			createNamespace(authRepoNamespace)
			upsertConfigMap(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "chart-www", Namespace: authRepoNamespace},
				Data:       map[string]string{"index.yaml": string(indexYAML)},
				BinaryData: map[string][]byte{authChartName + "-" + authChartVersion + ".tgz": chartTGZ},
			})
			upsertSecret(&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "chart-repo-tls", Namespace: authRepoNamespace},
				Type:       corev1.SecretTypeTLS,
				Data: map[string][]byte{
					corev1.TLSCertKey:       certPEM,
					corev1.TLSPrivateKeyKey: keyPEM,
				},
			})
			Expect(k8sClient.Create(testCtx, chartRepoDeployment())).To(Succeed())
			Expect(k8sClient.Create(testCtx, chartRepoService())).To(Succeed())
			Eventually(func(g Gomega) {
				podList := &corev1.PodList{}
				g.Expect(k8sClient.List(testCtx, podList, client.InNamespace(authRepoNamespace), client.MatchingLabels{"app": authRepoService})).To(Succeed())
				g.Expect(podList.Items).NotTo(BeEmpty())
				g.Expect(podList.Items[0].Status.Phase).To(Equal(corev1.PodRunning))
			}, 3*time.Minute, time.Second).Should(Succeed())

			upsertSecret(&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: authSecretName, Namespace: chartNs},
				Type:       corev1.SecretTypeBasicAuth,
				Data: map[string][]byte{
					corev1.BasicAuthUsernameKey: []byte(authRepoUser),
					corev1.BasicAuthPasswordKey: []byte(authRepoPassword),
				},
			})
			upsertConfigMap(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: authCAConfigMapName, Namespace: chartNs},
				Data:       map[string]string{"ca.crt": string(caPEM)},
			})
			upgradeOperatorForPrivateRepo(repoURL)

			DeferCleanup(func() {
				for _, namespace := range []string{authRegistrationNS, authProjectNS, authRepoNamespace} {
					ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
					_ = k8sClient.Delete(testCtx, ns)
				}
			})
		})

		It("starts the operator with the chart flag for the private CA", func() {
			deploy := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "helm-project-operator", Namespace: chartNs},
			}
			Eventually(Object(deploy), 3*time.Minute, time.Second).Should(HaveSuccessfulRollout())

			got := &appsv1.Deployment{}
			Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(deploy), got)).To(Succeed())
			Expect(got.Spec.Template.Spec.Containers[0].Args).To(ContainElement("--managed-chart-auth-secret=" + authSecretName))
			Expect(got.Spec.Template.Spec.Containers[0].Args).To(ContainElement("--managed-chart-repo-ca-config-map=" + authCAConfigMapName))

			// Rollout reports Ready before the new pod wins the leader lease. The previous
			// pod can still be leader for leaseDurationSeconds and would create the HelmChart
			// from the embedded chart.
			Eventually(func(g Gomega) {
				pods := &corev1.PodList{}
				g.Expect(k8sClient.List(testCtx, pods, client.InNamespace(chartNs), client.MatchingLabels{"app": "helm-project-operator"})).To(Succeed())
				var running string
				for _, pod := range pods.Items {
					if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning {
						running = pod.Name
					}
				}
				g.Expect(running).NotTo(BeEmpty())
				lease := &coordinationv1.Lease{}
				g.Expect(k8sClient.Get(testCtx, client.ObjectKey{Name: "helm-project-operator-dummy-lock", Namespace: chartNs}, lease)).To(Succeed())
				g.Expect(lease.Spec.HolderIdentity).NotTo(BeNil())
				g.Expect(*lease.Spec.HolderIdentity).To(Equal(running))
			}, 2*time.Minute, time.Second).Should(Succeed())
		})

		It("installs the chart from the private https repository", func() {
			createNamespace(authProjectNS)
			ns := &corev1.Namespace{}
			Expect(k8sClient.Get(testCtx, client.ObjectKey{Name: authProjectNS}, ns)).To(Succeed())
			if ns.Labels == nil {
				ns.Labels = map[string]string{}
			}
			ns.Labels[labelProjectID] = authProjectID
			Expect(k8sClient.Update(testCtx, ns)).To(Succeed())

			Eventually(Object(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: authRegistrationNS}}), 2*time.Minute, time.Second).Should(Exist())

			Expect(k8sClient.Create(testCtx, &v1alpha1.ProjectHelmChart{
				ObjectMeta: metav1.ObjectMeta{Name: authPHCName, Namespace: authRegistrationNS},
				Spec: v1alpha1.ProjectHelmChartSpec{
					HelmAPIVersion: DummyHelmAPIVersion,
					Values: v1alpha1.GenericMap{
						"data": map[string]interface{}{"source": authProofValue},
					},
				},
			})).To(Succeed())

			helmChartName := authPHCName + "-" + DummyReleaseName
			Eventually(func(g Gomega) {
				gotChart := &k3shelmv1.HelmChart{}
				g.Expect(k8sClient.Get(testCtx, client.ObjectKey{Name: helmChartName, Namespace: chartNs}, gotChart)).To(Succeed())
				g.Expect(gotChart.Spec.AuthSecret).NotTo(BeNil())
				g.Expect(gotChart.Spec.AuthSecret.Name).To(Equal(authSecretName))
				g.Expect(gotChart.Spec.RepoCAConfigMap).NotTo(BeNil())
				g.Expect(gotChart.Spec.RepoCAConfigMap.Name).To(Equal(authCAConfigMapName))
				g.Expect(gotChart.Spec.Repo).To(Equal(repoURL))
			}, 2*time.Minute, time.Second).Should(Succeed())

			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "helm-install-" + helmChartName, Namespace: chartNs}}
			Eventually(func() error {
				retJob, err := Object(job)()
				if err != nil {
					return err
				}
				if retJob.Status.Succeeded < 1 {
					return fmt.Errorf("job has not yet succeeded")
				}
				return nil
			}, 4*time.Minute, time.Second).Should(Succeed())

			proof := &corev1.ConfigMap{}
			Expect(k8sClient.Get(testCtx, client.ObjectKey{Name: helmChartName + "-proof", Namespace: authRegistrationNS}, proof)).To(Succeed())
			Expect(proof.Data["source"]).To(Equal(authProofValue))
		})
	})
}

func upgradeOperatorForPrivateRepo(repoURL string) {
	cmd := exec.CommandContext(testCtx, "helm", "upgrade", "--server-side=false",
		"-n", chartNs,
		"helm-project-operator",
		"../../examples/helm-project-operator/chart",
		"--reuse-values",
		"--set", "chartSource.name="+authChartName,
		"--set", "chartSource.version="+authChartVersion,
		"--set-string", "chartSource.repo="+repoURL,
		"--set", "chartSource.authSecretName="+authSecretName,
		"--set", "chartSource.repoCAConfigMapName="+authCAConfigMapName,
	)
	session, err := StartCmd(cmd)
	Expect(err).NotTo(HaveOccurred())
	Expect(session.Wait()).To(Succeed())
}

func packagePrivateChart(repoURL string) ([]byte, []byte) {
	dir, err := os.MkdirTemp("", "auth-proof-chart")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = os.RemoveAll(dir) })

	chartDir := filepath.Join(dir, "chart")
	wwwDir := filepath.Join(dir, "www")
	Expect(os.MkdirAll(filepath.Join(chartDir, "templates"), 0o755)).To(Succeed())
	Expect(os.MkdirAll(wwwDir, 0o755)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(chartDir, "Chart.yaml"), []byte(fmt.Sprintf(`apiVersion: v2
name: %s
description: private repository chart for the integration test
type: application
version: %s
appVersion: "0.1.0"
`, authChartName, authChartVersion)), 0o644)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(chartDir, "values.yaml"), []byte("data:\n  source: unset\n"), 0o644)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(chartDir, "templates", "configmap.yaml"), []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}-proof
data:
  source: {{ .Values.data.source | quote }}
`), 0o644)).To(Succeed())

	runCmd(dir, "helm", "package", chartDir, "-d", wwwDir)
	runCmd(dir, "helm", "repo", "index", wwwDir, "--url", repoURL)

	tgz, err := os.ReadFile(filepath.Join(wwwDir, authChartName+"-"+authChartVersion+".tgz"))
	Expect(err).NotTo(HaveOccurred())
	index, err := os.ReadFile(filepath.Join(wwwDir, "index.yaml"))
	Expect(err).NotTo(HaveOccurred())
	return tgz, index
}

func repoCerts(host string) (caPEM, certPEM, keyPEM []byte) {
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	Expect(err).NotTo(HaveOccurred())
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "chart-repo-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	Expect(err).NotTo(HaveOccurred())
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	serverKey, err := rsa.GenerateKey(rand.Reader, 2048)
	Expect(err).NotTo(HaveOccurred())
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{host, authRepoService + "." + authRepoNamespace + ".svc", authRepoService},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caTemplate, &serverKey.PublicKey, caKey)
	Expect(err).NotTo(HaveOccurred())
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(serverKey)})
	return caPEM, certPEM, keyPEM
}

func chartRepoDeployment() *appsv1.Deployment {
	script := fmt.Sprintf(`import base64, ssl
from http.server import BaseHTTPRequestHandler, HTTPServer
expected = "Basic " + base64.b64encode(b"%s:%s").decode()
class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.headers.get("Authorization") != expected:
            self.send_response(401)
            self.send_header("WWW-Authenticate", 'Basic realm="charts"')
            self.end_headers()
            return
        name = self.path.split("?", 1)[0].lstrip("/")
        try:
            data = open("/www/" + name, "rb").read()
        except FileNotFoundError:
            self.send_response(404)
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain("/tls/tls.crt", "/tls/tls.key")
httpd = HTTPServer(("0.0.0.0", 8443), Handler)
httpd.socket = ctx.wrap_socket(httpd.socket, server_side=True)
httpd.serve_forever()
`, authRepoUser, authRepoPassword)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: authRepoService, Namespace: authRepoNamespace},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": authRepoService}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": authRepoService}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:    "repo",
						Image:   "python:3.12-alpine",
						Command: []string{"python", "-c", script},
						Ports:   []corev1.ContainerPort{{ContainerPort: 8443}},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "www", MountPath: "/www"},
							{Name: "tls", MountPath: "/tls"},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: "www", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "chart-www"}}}},
						{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "chart-repo-tls"}}},
					},
				},
			},
		},
	}
}

func chartRepoService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: authRepoService, Namespace: authRepoNamespace},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": authRepoService},
			Ports: []corev1.ServicePort{{
				Port:       8443,
				TargetPort: intstr.FromInt(8443),
			}},
		},
	}
}

func createNamespace(name string) {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	err := k8sClient.Create(testCtx, ns)
	if err != nil && !apierrors.IsAlreadyExists(err) {
		Expect(err).NotTo(HaveOccurred())
	}
}

func upsertSecret(secret *corev1.Secret) {
	err := k8sClient.Create(testCtx, secret)
	if err == nil || !apierrors.IsAlreadyExists(err) {
		Expect(err).NotTo(HaveOccurred())
		return
	}
	current := &corev1.Secret{}
	Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(secret), current)).To(Succeed())
	current.Data = secret.Data
	current.Type = secret.Type
	Expect(k8sClient.Update(testCtx, current)).To(Succeed())
}

func upsertConfigMap(configMap *corev1.ConfigMap) {
	err := k8sClient.Create(testCtx, configMap)
	if err == nil || !apierrors.IsAlreadyExists(err) {
		Expect(err).NotTo(HaveOccurred())
		return
	}
	current := &corev1.ConfigMap{}
	Expect(k8sClient.Get(testCtx, client.ObjectKeyFromObject(configMap), current)).To(Succeed())
	current.Data = configMap.Data
	current.BinaryData = configMap.BinaryData
	Expect(k8sClient.Update(testCtx, current)).To(Succeed())
}

func runCmd(dir, name string, args ...string) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	session, err := StartCmd(cmd)
	Expect(err).NotTo(HaveOccurred())
	Expect(session.Wait()).To(Succeed())
}
