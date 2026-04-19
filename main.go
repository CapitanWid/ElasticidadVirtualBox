package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/mem"
)

// --- ESTRUCTURAS ---

type VirtualMachine struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type ElasticConfig struct {
	VMName      string  `json:"vm_name"`
	CPUMax      float64 `json:"cpu_max"`
	CPUMin      float64 `json:"cpu_min"`
	RAM         int     `json:"ram"`
	Cores       int     `json:"cores"`
	TimeWindow  int     `json:"time_window"`
	AutoEnabled bool    `json:"auto_enabled"`
}

var (
	configActual = ElasticConfig{
		VMName: "server-pro", CPUMax: 70, CPUMin: 20, RAM: 1024, Cores: 1, TimeWindow: 60, AutoEnabled: false,
	}
	configMutex sync.Mutex
	discoBase   = `D:\MaquinasVirtuales\Elasticidad\server-debian\server-debian.vdi`
	baseFolder  = `D:\MaquinasVirtuales\Elasticidad`
	miInterfaz  = "RZ616 Wi-Fi 6E 160MHz"
	sshUser     = "root"

	timeAboveMax = 0
	timeBelowMin = 0
)

// --- WORKER DE MONITOREO AUTOMÁTICO ---

func monitorElasticidad() {
	for {
		configMutex.Lock()
		auto := configActual.AutoEnabled
		max := configActual.CPUMax
		min := configActual.CPUMin
		window := configActual.TimeWindow
		configMutex.Unlock()

		if auto {
			c, _ := cpu.Percent(time.Second, false)
			cpuUso := c[0]

			if cpuUso > max {
				timeAboveMax++
				timeBelowMin = 0
			} else if cpuUso < min {
				timeBelowMin++
				timeAboveMax = 0
			} else {
				timeAboveMax = 0
				timeBelowMin = 0
			}

			if timeAboveMax >= window {
				fmt.Println("🚀 Escalado Automático: Umbral superado.")
				go lanzarNuevaInstanciaAutomatica()
				timeAboveMax = 0
			}

			if timeBelowMin >= window {
				fmt.Println("📉 Reducción Automática: Carga mínima detectada.")
				go eliminarInstanciaMasReciente()
				timeBelowMin = 0
			}
		}
		time.Sleep(1 * time.Second)
	}
}

// --- ACCIONES AUTOMÁTICAS (NO TOCAR) ---

func lanzarNuevaInstanciaAutomatica() {
	newName := fmt.Sprintf("auto-server-%d", time.Now().Unix()%10000)
	fmt.Printf("🤖 Creando instancia automática: %s\n", newName)

	exec.Command("vboxmanage", "createvm", "--name", newName, "--groups", "/Elasticidad", "--basefolder", baseFolder, "--register").Run()
	exec.Command("vboxmanage", "modifyvm", newName, "--memory", "1024", "--nic1", "bridged", "--bridgeadapter1", miInterfaz).Run()
	exec.Command("vboxmanage", "storagectl", newName, "--name", "SATA", "--add", "sata").Run()
	exec.Command("vboxmanage", "storageattach", newName, "--storagectl", "SATA", "--port", "0", "--device", "0", "--type", "hdd", "--medium", discoBase).Run()
	exec.Command("vboxmanage", "startvm", newName, "--type", "headless").Run()

	esperarEstado(newName, "running")
	time.Sleep(15 * time.Second)
	if ip := getVMIP(newName); ip != "" {
		actualizarHAProxy()
		ejecutarCarga(ip)
	}
}

func eliminarInstanciaMasReciente() {
	vms := getVirtualBoxVMs()
	for _, vm := range vms {
		if strings.HasPrefix(vm.Name, "auto-server-") {
			fmt.Printf("🗑️ Auto-Scaling: Eliminando %s por baja actividad\n", vm.Name)
			exec.Command("vboxmanage", "controlvm", vm.Name, "poweroff").Run()
			esperarEstado(vm.Name, "poweroff")
			exec.Command("vboxmanage", "unregistervm", vm.Name, "--delete").Run()
			actualizarHAProxy()
			return
		}
	}
}

// --- HANDLERS HTTP  ---

func configHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var temp map[string]interface{}
		json.NewDecoder(r.Body).Decode(&temp)
		configMutex.Lock()

		if v, ok := temp["vm_name"].(string); ok {
			configActual.VMName = v
		}
		if v, ok := temp["ram"].(float64); ok {
			configActual.RAM = int(v)
		}
		if v, ok := temp["cores"].(float64); ok {
			configActual.Cores = int(v)
		}
		if v, ok := temp["cpu_max"].(float64); ok {
			configActual.CPUMax = v
		}
		if v, ok := temp["cpu_min"].(float64); ok {
			configActual.CPUMin = v
		}
		if v, ok := temp["time_window"].(float64); ok {
			configActual.TimeWindow = int(v)
		}
		if v, ok := temp["auto_enabled"].(bool); ok {
			configActual.AutoEnabled = v
		}
		configMutex.Unlock()
		w.WriteHeader(http.StatusOK)
		return
	}
	configMutex.Lock()
	defer configMutex.Unlock()
	json.NewEncoder(w).Encode(configActual)
}

func crearVMHandler(w http.ResponseWriter, r *http.Request) {
	configMutex.Lock()
	name := configActual.VMName
	ram := fmt.Sprintf("%d", configActual.RAM)
	cpus := fmt.Sprintf("%d", configActual.Cores)
	configMutex.Unlock()

	fmt.Printf("🛠️ Creando VM Manual (%s): %s | RAM: %s | CPU: %s\n", miInterfaz, name, ram, cpus)

	exec.Command("vboxmanage", "createvm", "--name", name, "--groups", "/Elasticidad", "--basefolder", baseFolder, "--register").Run()
	exec.Command("vboxmanage", "modifyvm", name, "--memory", ram, "--cpus", cpus, "--ostype", "Debian_64", "--nic1", "bridged", "--bridgeadapter1", miInterfaz).Run()
	exec.Command("vboxmanage", "storagectl", name, "--name", "SATA", "--add", "sata").Run()
	exec.Command("vboxmanage", "storageattach", name, "--storagectl", "SATA", "--port", "0", "--device", "0", "--type", "hdd", "--medium", discoBase).Run()
	exec.Command("vboxmanage", "startvm", name, "--type", "headless").Run()

	go func() {
		esperarEstado(name, "running")
		fmt.Printf("⏳ %s en línea, negociando IP...\n", name)
		time.Sleep(15 * time.Second)
		if ip := getVMIP(name); ip != "" {
			fmt.Printf("📍 IP detectada: %s. Sincronizando balanceador...\n", ip)
			actualizarHAProxy()
			ejecutarCarga(ip)
		} else {
			fmt.Println("❌ Error: No se detectó IP para", name)
		}
	}()
	w.WriteHeader(http.StatusOK)
}

func eliminarVMHandler(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("vm")
	if name == "" || name == "server-debian" {
		http.Error(w, "Prohibido", http.StatusForbidden)
		return
	}
	fmt.Printf("🗑️ Eliminando %s manualmente...\n", name)
	exec.Command("vboxmanage", "controlvm", name, "poweroff").Run()
	esperarEstado(name, "poweroff")
	time.Sleep(1 * time.Second)
	exec.Command("vboxmanage", "unregistervm", name, "--delete").Run()
	go actualizarHAProxy()
	w.WriteHeader(http.StatusOK)
}

// --- SOPORTE ---

func statsHandler(w http.ResponseWriter, r *http.Request) {
	c, _ := cpu.Percent(time.Second, false)
	m, _ := mem.VirtualMemory()
	json.NewEncoder(w).Encode(struct {
		CPU float64          `json:"cpu"`
		RAM float64          `json:"ram"`
		VMs []VirtualMachine `json:"vms"`
	}{CPU: c[0], RAM: m.UsedPercent, VMs: getVirtualBoxVMs()})
}

func getVirtualBoxVMs() []VirtualMachine {
	var vms []VirtualMachine
	out, _ := exec.Command("vboxmanage", "list", "vms").Output()
	lines := strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	for _, line := range lines {
		parts := strings.Split(line, "\"")
		if len(parts) > 1 {
			name := parts[1]
			info, _ := exec.Command("vboxmanage", "showvminfo", name, "--machinereadable").Output()
			if strings.Contains(string(info), "groups=\"/Elasticidad\"") {
				st := "powered off"
				if strings.Contains(string(info), "VMState=\"running\"") {
					st = "running"
				}
				vms = append(vms, VirtualMachine{Name: name, Status: st})
			}
		}
	}
	return vms
}

func getVMIP(name string) string {
	for i := 0; i < 25; i++ {
		out, _ := exec.Command("vboxmanage", "guestproperty", "get", name, "/VirtualBox/GuestInfo/Net/0/V4/IP").Output()
		if strings.Contains(string(out), "Value:") {
			return strings.TrimSpace(strings.Replace(string(out), "Value:", "", 1))
		}
		time.Sleep(2 * time.Second)
	}
	return ""
}

func actualizarHAProxy() {
	vms := getVirtualBoxVMs()
	var serversConf strings.Builder
	for _, vm := range vms {
		if vm.Status == "running" && vm.Name != "server-debian" {
			if ip := getVMIP(vm.Name); ip != "" {
				serversConf.WriteString(fmt.Sprintf("    server %s %s:80 check\n", vm.Name, ip))
			}
		}
	}
	configScript := fmt.Sprintf("sudo sh -c 'cat <<EOF > /etc/haproxy/haproxy.cfg\nglobal\n    daemon\ndefaults\n    mode http\n    timeout connect 5000ms\n    timeout client 50000ms\n    timeout server 50000ms\nfrontend http_front\n    bind *:80\n    default_backend http_back\nbackend http_back\n    balance roundrobin\n%s\nEOF'\nsudo systemctl reload haproxy", serversConf.String())
	if ipBalancer := getVMIP("server-debian"); ipBalancer != "" {
		exec.Command("ssh", "-o", "StrictHostKeyChecking=no", sshUser+"@"+ipBalancer, configScript).Run()
	}
}

func ejecutarCarga(ip string) {
	exec.Command("ssh", "-o", "StrictHostKeyChecking=no", sshUser+"@"+ip, "stress-ng --cpu 0 --cpu-load 80 --timeout 240s").Start()
}

func esperarEstado(name string, estadoObjetivo string) {
	for i := 0; i < 30; i++ {
		out, _ := exec.Command("vboxmanage", "showvminfo", name, "--machinereadable").Output()
		if strings.Contains(string(out), "VMState=\""+estadoObjetivo+"\"") {
			break
		}
		time.Sleep(1 * time.Second)
	}
}

func main() {
	go monitorElasticidad()
	http.Handle("/", http.FileServer(http.Dir("./")))
	http.HandleFunc("/api/data", statsHandler)
	http.HandleFunc("/api/config", configHandler)
	http.HandleFunc("/api/crear", crearVMHandler)
	http.HandleFunc("/api/eliminar", eliminarVMHandler)
	fmt.Println("🚀 VM Core Monitor - Capitán | http://localhost:8080")
	http.ListenAndServe(":8080", nil)
}
