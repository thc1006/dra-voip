/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

/*
 * Prints the settings pjsua takes from its arguments, as its "dc" command
 * logs them. Linked with pjsua's objects but main.o.
 */
#include <stdio.h>
#include "pjsua_app_common.h"

int main(int argc, char *argv[])
{
    static char buf[PJSUA_APP_SETTINGS_SIZE];
    pj_str_t uri;
    int len;

    pj_log_set_level(1);
    if (pjsua_create() != PJ_SUCCESS)
        return 1;
    app_config.pool = pjsua_pool_create("settings_dump", 1000, 1000);
    if (load_config(argc, argv, &uri) != PJ_SUCCESS)
        return 1;
    len = write_settings(&app_config, buf, sizeof(buf));
    if (len < 1)
        return 1;
    fwrite(buf, 1, len, stdout);
    return 0;
}
