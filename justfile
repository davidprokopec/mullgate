binary := "mullvad-switcher"
host := "100.94.117.15"
user := "ubuntu"
remote_path := "/usr/local/bin/" + binary
service := "mullvad-switcher.service"
image := "mullvad-tailscale"
kratos := "kratos"

build:
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o {{binary}} .

deploy: build
    rsync -avz {{binary}} {{user}}@{{host}}:/tmp/{{binary}}
    rsync -avz {{service}} {{user}}@{{host}}:/tmp/{{service}}
    ssh {{user}}@{{host}} 'sudo mv /tmp/{{binary}} {{remote_path}} && sudo chmod +x {{remote_path}} && sudo mv /tmp/{{service}} /etc/systemd/system/{{service}} && sudo systemctl daemon-reload && sudo systemctl enable {{service}} && sudo systemctl restart {{service}}'
    @echo "Deployed. UI at http://{{host}}:8080"

install-service:
    rsync -avz {{service}} {{user}}@{{host}}:/tmp/{{service}}
    ssh {{user}}@{{host}} 'sudo mv /tmp/{{service}} /etc/systemd/system/{{service}} && sudo systemctl daemon-reload && sudo systemctl enable {{service}} && sudo systemctl restart {{service}}'

logs:
    ssh {{user}}@{{host}} 'sudo journalctl -u {{service}} -f'

status:
    ssh {{user}}@{{host}} 'sudo systemctl status {{service}}'

clean:
    rm -f {{binary}}

# Container recipes
build-container arch='arm64':
    docker build --platform linux/{{arch}} --load -t {{image}}:latest .

push-container:
    docker save {{image}}:latest | ssh {{kratos}} 'docker load'
